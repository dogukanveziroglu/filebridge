package rcl

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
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
	s3      *S3      // without the client, see S3
	located sync.Map // the buckets that Locate is done with
	// locating has room for the one that looks for the region of the bucket, see S3.canMove. If several hear at the same time that it is
	// another one, rclone only helps the first.
	locating chan struct{}
	// Jumps says by the backend of an FTP server whether that begins to send a file where it is told to, once somebody has tried it.
	Jumps sync.Map

	mu    sync.Mutex
	whole map[string]version // by path, see isWhole
}

func newBackend(o *opening, f fs.Fs) *Backend {
	return &Backend{Fs: f, opening: o, hashes: sync.OnceValue(f.Hashes), s3: optionsOfS3(o, f), locating: make(chan struct{}, 1)}
}

// Use runs fn on the open backends of one or more connections, in the order of ids. It
// differs from an API call in the time limit without progress, which is long enough for the
// copy of a file: fn has to call Progress for every sign of life. Like Do, it returns when ctx
// ends, even if fn has not, and its error is always a wire.Error, or an OpenError around one.
func (r *Runtime) Use(ctx context.Context, ids []string, fn func(ctx context.Context, backends []*Backend) error) error {
	return r.useFor(ctx, ids, r.limits.transfer, func([]*Backend) time.Duration { return r.limits.transfer }, fn)
}

// UseSoon is Use for a request that a server answers at once, with the time limit of an API call. Only
// the list of a folder gets more time, see Unhurried.
func (r *Runtime) UseSoon(ctx context.Context, id string, fn func(ctx context.Context, b *Backend) error) error {
	limit := func(b []*Backend) time.Duration {
		if b[0].Any(func(f fs.Fs) bool { _, ok := f.(*ftp.Fs); return ok }) {
			return r.limits.call + folderPatience // rclone lists a folder for every question about something in it
		}
		return r.limits.call
	}
	if _, isKnown := pace.WhoIn(ctx); !isKnown {
		ctx = pace.With(ctx, pace.Who{IsAwaited: true}) // for its content, if it reads any
	}
	return r.useFor(Unhurried(ctx), []string{id}, r.limits.call, limit, func(ctx context.Context, b []*Backend) error { return fn(ctx, b[0]) })
}

// folderPatience is how much longer than for an API call a server may be silent while it lists a folder.
// Many read all the names before they send the first one.
const folderPatience = 2 * time.Minute

type unhurriedKey struct{}

// Unhurried returns a context in which the server gets more time to list a folder. It is for work in the
// background. A user who looks at an empty window rather hears at once that a server does not answer.
func Unhurried(ctx context.Context) context.Context {
	return context.WithValue(ctx, unhurriedKey{}, true)
}

// Outlive returns a context for a request whose answer somebody has to know. It goes on when its call has
// ended for the caller, until the runtime closes. rclone gives up after five minutes without an answer.
func (r *Runtime) Outlive(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	unhook := context.AfterFunc(r.running, func() { cancel(context.Cause(r.running)) })
	return ctx, func() {
		unhook()
		cancel(nil)
	}
}

// useFor is Use with other times. If a call has waited for as long as patience, the next one opens the connection again, because
// this one can be lost without anybody noticing. The call goes on for as long as limit.
func (r *Runtime) useFor(ctx context.Context, ids []string, patience time.Duration, limit func([]*Backend) time.Duration, fn func(ctx context.Context, backends []*Backend) error) error {
	var calls []*call
	var backends []*Backend
	for _, id := range ids {
		c, err := r.acquireSoon(ctx, id, patience)
		if err != nil {
			for _, c := range calls {
				r.release(c, false)
			}
			return &OpenError{Connection: id, Err: err}
		}
		calls, backends = append(calls, c), append(backends, c.door)
	}
	ctx, cancel := withIdleLimit(ctx, limit(backends))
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

// acquireSoon is acquire with the time limit of an API call for opening a backend.
func (r *Runtime) acquireSoon(ctx context.Context, id string, patience time.Duration) (*call, error) {
	asked := time.Now()
	ctx, cancel := withIdleLimit(ctx, r.limits.call)
	defer cancel()
	return r.acquire(ctx, id, asked, patience)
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

// Pause says that the caller of Use waits for something else than the server until done is called. That time does not count, and
// nobody takes the connection for lost because of it.
func Pause(ctx context.Context) (done func()) {
	pause, _ := ctx.Value(pauseKey{}).(func(isPaused bool))
	if pause == nil {
		return func() {}
	}
	pause(true)
	return func() { pause(false) }
}

// WithLimit returns a context with the time limit of Use: it ends once nobody has called Progress for so long. The tests
// of other packages use it to see whether their work shows enough signs of life.
func WithLimit(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return withIdleLimit(ctx, limit)
}

// Hashes returns the kinds of hashes that the backend knows. Fs.Hashes must not be called
// directly: the sftp backend asks the server on the first call, without a lock.
func (b *Backend) Hashes() hash.Set { return b.hashes() }

// CodeOf returns the code that an error of this backend gets when Use returns it.
func (b *Backend) CodeOf(err error) wire.Code {
	return wire.CodeOf(mapError(lostFTP(err, b.opening), b.opening))
}

// WasLost reports whether an error says that the connection has ended without an answer. A server or a
// gateway that says that it has no time now gets the same code, but it has answered.
func (b *Backend) WasLost(err error) bool {
	return isUnreachable(lostFTP(err, b.opening)) && httpStatus(err) == 0
}

// HasAnswered reports whether an error comes from an answer, of the server or of a gateway, and not from a connection that
// has ended or was silent.
func (b *Backend) HasAnswered(err error) bool {
	if httpStatus(err) != 0 {
		return true
	}
	if b.Any(func(f fs.Fs) bool { _, ok := f.(*webdav.Fs); return ok }) {
		return false // each of its answers has a status
	}
	code := b.CodeOf(err)
	return code != wire.CodeRemoteUnreachable && code != wire.CodeRemoteTimeout
}

// Any reports whether the backend, or one that it is built on, matches. The features of a
// wrapper do not tell everything about what is below.
func (b *Backend) Any(match func(f fs.Fs) bool) bool { return b.opening.any(match) }

// IsAway reports whether something of the backend is not on this computer.
func (b *Backend) IsAway() bool { return b.opening.sending.goesOut.Load() }

// IsDirect reports whether files are uploaded directly to their final name. That is safe in
// object stores, where a file appears when it is complete. Everywhere else a half-written
// file is visible, or nobody knows: rclone sets the flag only for some backends, and not for
// webdav, where it depends on the server. There, only a target that cannot rename leaves no
// choice.
func (b *Backend) IsDirect() bool {
	features := b.Fs.Features()
	return features.Move == nil || features.BucketBased && !b.ShowsUploads()
}

// MayHideDots reports whether an FTP server may keep quiet about names that start with a dot. See
// WhyHidden.
func (b *Backend) MayHideDots() bool {
	return b.Any(func(f fs.Fs) bool { _, ok := f.(*ftp.Fs); return ok && !isOn(f, "ForceListHidden") })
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
// errors.ErrUnsupported if the backend has no such request. On the local disk and on SFTP and SMB
// servers, a link that leads nowhere is there too.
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
		if isMissing(err) {
			return false, nil
		}
		return err == nil, err
	case *smb.Fs:
		if isShare(f, path) {
			return false, errors.ErrUnsupported // a share: rclone says yes without asking
		}
	case *sftp.Fs, *webdav.Fs:
	default:
		return false, errors.ErrUnsupported
	}
	_, err := newObject(ctx, b.Fs, path)
	switch {
	case err == nil, errors.Is(err, fs.ErrorIsDir):
		return true, nil
	case errors.Is(err, fs.ErrorObjectNotFound):
		return b.HasDeadLink(ctx, path)
	}
	return false, err
}

// HasDeadLink reports whether something has a path of which an SFTP or SMB server says that there is
// nothing. That is a link that leads nowhere.
func (b *Backend) HasDeadLink(ctx context.Context, path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	path, err := b.Path(path)
	if err != nil {
		return false, err
	}
	_, err = lstatOnServer(ctx, b.Fs, path)
	if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// lstatOnServer describes something on a server without following a link, if there is such a request.
func lstatOnServer(ctx context.Context, f fs.Fs, path string) (os.FileInfo, error) {
	switch f := f.(type) {
	case *sftp.Fs:
		return lstatOnSFTP(ctx, f, path)
	case *smb.Fs:
		if !isShare(f, path) {
			return lstatOnSMB(ctx, f, path, false)
		}
	}
	return nil, errors.ErrUnsupported
}

// mostLooks is how often somebody asks for a file of which the server has just said that it is not there, and then that it is. It can have come between the two
// answers: while a new version takes the place of an old one, nothing has the name for a moment.
const mostLooks = 3

// Look describes one file or folder without reading the folder that it is in, if the server can say it
// in another way. A symbolic link of the local disk is a link, and so is one on an SFTP or SMB server
// whose target nobody can see. The error is path_not_found only if there is certainly nothing; for
// that, most servers have to list the folder. See also IsUnseen.
func (b *Backend) Look(ctx context.Context, path string) (wire.Entry, error) {
	path, err := b.Path(path)
	if err != nil {
		return wire.Entry{}, err
	}
	ctx = b.opening.mark(ctx)
	name, start := path[strings.LastIndex(path, "/")+1:], time.Now()
	ask := false
	switch f := b.Fs.(type) {
	case *local.Fs:
		return lookOnDisk(f, path, name)
	case *sftp.Fs, *webdav.Fs:
		ask = true
	case *smb.Fs:
		ask = !isShare(f, path) // see Has
	}
	var denied error
	for tries := 1; ask; tries++ {
		o, err := newObject(ctx, b.Fs, path)
		switch {
		case err == nil && !o.Storable():
			return withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.Special}), nil
		case err == nil:
			return newEntry(ctx, b.Fs, o, name, start), nil
		case errors.Is(err, fs.ErrorIsDir):
			return withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.Folder}), nil
		case errorCode(err) == wire.CodeRemoteDenied:
			denied = err // perhaps only what a link leads to
		case !isNotFound(err):
			return wire.Entry{}, err
		}
		progress(ctx) // the server has just answered
		info, err := lstatOnServer(ctx, b.Fs, path)
		switch {
		case errors.Is(err, errors.ErrUnsupported):
			ask = false
		case err == nil && info.Mode()&os.ModeSymlink != 0:
			return withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.Link}), nil
		case denied != nil:
			return wire.Entry{}, denied
		case errors.Is(err, os.ErrNotExist):
			return wire.Entry{}, errMissing(b.Fs, path)
		case err != nil:
			return wire.Entry{}, err
		case tries == mostLooks:
			return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is there but cannot be opened", path)
		}
	}
	entry, _, err := find(ctx, b.Fs, path)
	if denied != nil && wire.CodeOf(err) == wire.CodePathNotFound {
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteDenied, "the server lets nobody see %q, and its folder does not show it, as with a link that leads nowhere on Apache: %w", path, denied)
	}
	if err != nil && denied != nil {
		return wire.Entry{}, denied
	}
	return entry, err
}

// lookOnDisk is Look for the local disk.
func lookOnDisk(f *local.Fs, path, name string) (wire.Entry, error) {
	info, err := os.Lstat(pathOnDisk(f, path))
	if err == nil && info.Mode()&os.ModeSymlink != 0 && isOn(f, "FollowSymlinks") {
		// The listing shows what the link leads to, if that is there.
		if target, statErr := os.Stat(pathOnDisk(f, path)); statErr == nil {
			info = target
		}
	}
	switch {
	case isMissing(err) && strings.HasSuffix(name, fs.LinkSuffix) && isOn(f, "TranslateSymlinks"):
		return wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q stands for a link, which can only be read and copied while the option links of the connection is on", shown(f, path))
	case isTooLong(err): // nothing new can get that name either, and a volume has to say so
		return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist: %w", shown(f, path), syscall.ENAMETOOLONG)
	case isMissing(err), errors.Is(err, syscall.ENOTDIR):
		return wire.Entry{}, wire.Errorf(wire.CodePathNotFound, "%q does not exist", shown(f, path))
	case err != nil:
		return wire.Entry{}, err
	}
	if err := checkShort(f, path); err != nil {
		return wire.Entry{}, err
	}
	entry := withRawPath(wire.Entry{Name: name, Path: path, Kind: wire.Special})
	switch mode := info.Mode(); {
	case mode.IsRegular():
		size := info.Size()
		entry.Kind, entry.Size = wire.File, &size
	case mode.IsDir():
		entry.Kind = wire.Folder
	case isLinkOnDisk(pathOnDisk(f, path), mode):
		entry.Kind = wire.Link
		return entry, nil
	default:
		return entry, nil
	}
	if t := info.ModTime().UTC(); t.Unix() != 0 { // as in modTime
		entry.MTime = &t
	}
	if runtime.GOOS != "windows" { // see modeOf
		entry.Mode = shownMode(info.Mode())
	}
	return entry, nil
}

// ShortName is the error of Look for a name that is only the short one of something, see names.ShortName.
type ShortName = ourNames.ShortName

func checkShort(f *local.Fs, path string) error {
	if long := lookForLongName(pathOnDisk(f, path)); long != "" {
		return wire.Errorf(wire.CodeBadRequest, "%w", ShortName{Name: path[strings.LastIndex(path, "/")+1:], Long: long})
	}
	return nil
}

var lookForLongName = longName // tests change it

// CheckShort returns a ShortName if something is only found under that. No other place than a disk of Windows has such names.
func (b *Backend) CheckShort(path string) error {
	f, ok := b.Fs.(*local.Fs)
	if !ok {
		return nil
	}
	return checkShort(f, path)
}

// isTooLong reports whether nothing on this computer can have a name, because that is too long. Windows says ERROR_INVALID_NAME or
// ERROR_FILENAME_EXCED_RANGE then, for which Go has no names there.
func isTooLong(err error) bool {
	if runtime.GOOS == "windows" {
		return errors.Is(err, syscall.Errno(123)) || errors.Is(err, syscall.Errno(206))
	}
	return errors.Is(err, syscall.ENAMETOOLONG)
}

// ListsLinks reports whether listings show a symbolic link as a link, and not as what it leads to. Only
// the local disk does.
func (b *Backend) ListsLinks() bool {
	f, ok := b.Fs.(*local.Fs)
	return ok && !isOn(f, "FollowSymlinks")
}

// NamesIn returns every name that the server shows in a folder, also those that a listing leaves out
// because nobody can open what has them, or because several things have the same one. isAll says that
// there are certainly no others.
func (b *Backend) NamesIn(ctx context.Context, dir string) (names []string, isAll bool, err error) {
	ctx = b.opening.mark(ctx)
	if dir, err = ownPath(b.Fs, dir); err != nil {
		return nil, false, err
	}
	listing, err := contentsOf(ctx, b.Fs, dir)
	if err != nil && !listing.hasOnlyLeftOut() {
		return nil, false, err
	}
	names = slices.Concat(listing.dead, listing.twins)
	for _, entry := range listing.Entries {
		names = append(names, entry.Name)
	}
	return names, listing.allNames, nil
}

// isShare reports whether a path is a share and not something in one.
func isShare(f *smb.Fs, path string) bool {
	return !strings.Contains(strings.Trim(f.Root()+"/"+path, "/"), "/")
}

// Flush returns when a file or a folder of the local disk survives a power failure; for a
// folder, that means the names in it. rclone never waits for the disk, so a copy could be
// verified and still be lost. What a server does with its disk is not in our hands.
func (b *Backend) Flush(path string) error {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return nil
	}
	name, mode := pathOnDisk(disk, path), os.O_RDONLY|syscall.O_NONBLOCK // a pipe would wait for somebody who writes
	if runtime.GOOS == "windows" {
		// Windows wants the right to write, and has no such call for folders.
		if info, err := os.Stat(name); err != nil || info.IsDir() {
			return err
		}
		mode = os.O_RDWR
	}
	f, err := openNow(context.Background(), name, mode)
	if runtime.GOOS == "windows" && errors.Is(err, os.ErrPermission) {
		return nil // whoever makes such a file brings it to the disk as long as it is open, see finishNew
	}
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() && !info.IsDir() {
		err = errOther(path)
	}
	if err != nil {
		return errors.Join(err, f.Close())
	}
	return flushAndClose(f)
}

func flushAndClose(f *os.File) error { return errors.Join(Sync(f), f.Close()) }

// Sync returns when what is in an open file survives a power failure. Some file systems, mostly those in a network, have no such call, and then it
// returns at once.
func Sync(f *os.File) error {
	if err := f.Sync(); !hasNoSync(err) {
		return err
	}
	return nil
}

// hasNoSync reports whether an error says that a file system has no such call. Windows has a number for it that Go does not know, and that is EPERM
// on all other systems.
func hasNoSync(err error) bool {
	return errors.Is(err, errors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) || runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1))
}

// IsSame reports whether two paths of the local disk are one name in one folder, although they are not
// written alike, because one of them goes through a link. For all other backends it is false.
func (b *Backend) IsSame(one, other string) bool {
	disk, ok := b.Fs.(*local.Fs)
	nameOf := func(path string) string { return path[strings.LastIndex(path, "/")+1:] }
	if !ok || nameOf(one) != nameOf(other) {
		return false
	}
	first, err := os.Stat(filepath.Dir(pathOnDisk(disk, one)))
	if err != nil {
		return false
	}
	second, err := os.Stat(filepath.Dir(pathOnDisk(disk, other)))
	return err == nil && os.SameFile(first, second)
}

// RenameOnDisk gives something on the local disk another place on the same disk. If that name is
// taken, also by a link to nowhere, the error is os.ErrExist and nothing has changed, even if it was
// taken a moment ago. Only a file system that has no such call, such as NFS, is asked before. Every
// error has the number that the system gives. It makes no folder. The error is
// errors.ErrUnsupported if the backend is not the local disk.
func (b *Backend) RenameOnDisk(from, to string) error {
	disk, ok := b.Fs.(*local.Fs)
	if !ok {
		return errors.ErrUnsupported
	}
	return renameWith(renameNoReplace, pathOnDisk(disk, from), pathOnDisk(disk, to))
}

func renameWith(noReplace func(from, to string) error, from, to string) error {
	err := noReplace(from, to)
	if errors.Is(err, errors.ErrUnsupported) {
		// The simple call replaces a file, but not a folder with something in it. It also tells
		// this case from others that have the same number.
		switch _, lookErr := os.Lstat(to); {
		case lookErr == nil:
			err = os.ErrExist
		case !errors.Is(lookErr, os.ErrNotExist):
			err = lookErr
		default:
			return os.Rename(from, to)
		}
	}
	if err != nil {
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
	for tries := 1; ; tries++ {
		start := time.Now()
		o, err := newObject(ctx, b.Fs, path)
		switch {
		case err == nil && !o.Storable():
			// Reading from a pipe, for example, can wait for ever.
			return nil, wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is not a regular file", path)
		case err == nil:
			if err := mayRead(o); err != nil {
				return nil, wire.Entry{}, err
			}
			e := newEntry(ctx, b.Fs, o, path[strings.LastIndex(path, "/")+1:], start)
			if err := b.isWhole(ctx, path, o, e); err != nil {
				return nil, wire.Entry{}, err
			}
			return o, e, nil
		case !isNotFound(err) && !errors.Is(err, fs.ErrorIsDir) && !errors.Is(err, fs.ErrorNotAFile):
			return nil, wire.Entry{}, err
		}
		wasMissing := isNotFound(err)
		progress(ctx) // the server has just answered
		entry, err := lookUp(ctx, b.Fs, path)
		switch {
		case err != nil:
			return nil, wire.Entry{}, err
		case entry.Kind == wire.Folder:
			return nil, wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is a folder", path)
		case !wasMissing || tries == mostLooks:
			return nil, wire.Entry{}, wire.Errorf(wire.CodeRemoteError, "%q is there but cannot be opened", path)
		}
	}
}
