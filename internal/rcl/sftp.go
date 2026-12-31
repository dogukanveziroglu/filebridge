package rcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe" // also for go:linkname

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"golang.org/x/crypto/ssh"
)

// lstatOnSFTP describes something on an SFTP server without following a link. rclone always follows them,
// and then the server says that there is nothing if a link leads nowhere. But the sftp-server of OpenSSH
// replaces such a link when another link or a special file gets its name.
func lstatOnSFTP(ctx context.Context, f *sftp.Fs, name string) (os.FileInfo, error) {
	defer keepOpen(f)()
	_, info, err := askSFTP(ctx, f, name)
	return info, err
}

// FollowsLink reports whether something is a link that an SFTP server takes for what it leads to when it
// describes it. ProFTPD does the same when it gives a link another name: it moves the file or folder that
// the link leads to. For all other backends it is false.
func (b *Backend) FollowsLink(ctx context.Context, path string) (bool, error) {
	info, isLink, err := b.lookOnSFTP(ctx, path)
	switch {
	case errors.Is(err, errors.ErrUnsupported):
		return false, nil
	case err != nil && IsAnswerOfSFTP(err):
		info, err = nil, nil // the target says enough
	}
	return isLink && (info == nil || info.Mode()&os.ModeSymlink == 0), err
}

// IsFolder reports whether something on the local disk or on an SFTP server is a folder, and not a link to one.
// For all other backends the error is errors.ErrUnsupported.
func (b *Backend) IsFolder(ctx context.Context, path string) (bool, error) {
	if _, ok := b.Fs.(*local.Fs); ok {
		name, err := b.OnDisk(path)
		if err != nil {
			return false, err
		}
		info, err := os.Lstat(name)
		return err == nil && info.IsDir(), err
	}
	info, isLink, err := b.lookOnSFTP(ctx, path)
	return !isLink && info != nil && info.IsDir(), err
}

// lookOnSFTP describes something on an SFTP server without following a link. There is no info if the server
// says that there is nothing. isLink says that it is a link: by its own answer, or because it has a target, which only a link has. Some
// servers show a link as what it leads to, and others do not tell its target.
func (b *Backend) lookOnSFTP(ctx context.Context, path string) (info os.FileInfo, isLink bool, err error) {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return nil, false, errors.ErrUnsupported
	}
	if path, err = b.Path(path); err != nil {
		return nil, false, err
	}
	defer keepOpen(f)()
	client, info, err := askSFTP(ctx, f, path)
	if client == nil {
		return nil, false, err
	}
	_, linkErr := client.ReadLink(pathOnSFTP(f, path))
	switch {
	case linkErr != nil && !IsAnswerOfSFTP(linkErr):
		return nil, false, linkErr
	case errors.Is(err, os.ErrNotExist):
		return nil, linkErr == nil, nil
	}
	return info, linkErr == nil || info != nil && info.Mode()&os.ModeSymlink != 0, err
}

// WithSFTP runs fn with a connection to the SFTP server, which stays open until fn returns. Others use it at
// the same time. at returns the path that the server knows for one in the connection. path is where to look
// first, to see whether the connection still works. For all other backends the error is
// errors.ErrUnsupported.
func (b *Backend) WithSFTP(ctx context.Context, path string, fn func(c *pkgsftp.Client, at func(path string) string) error) error {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return errors.ErrUnsupported
	}
	defer keepOpen(f)()
	client, _, err := askSFTP(ctx, f, path)
	if client == nil {
		return err
	}
	return fn(client, func(path string) string { return pathOnSFTP(f, path) })
}

// WithOwnSFTP is WithSFTP with a connection that nobody else uses until fn returns, for questions that a dead disk leaves without an
// answer.
func (b *Backend) WithOwnSFTP(ctx context.Context, fn func(c *pkgsftp.Client, at func(path string) string) error) (err error) {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return errors.ErrUnsupported
	}
	c, err := getSFTPConnection(f, ctx)
	if err != nil {
		return err
	}
	client, giveBack := c.sftpClient, lend(ctx, f, c)
	defer func() { giveBack(err) }()
	return fn(client, func(path string) string { return pathOnSFTP(f, path) })
}

// newObject is NewObject of a backend. On an SFTP server, the question goes over a connection that is cut when it has no answer: if the
// number of connections is limited, one dead file would otherwise keep one of them for as long as the engine runs.
func newObject(ctx context.Context, f fs.Fs, remote string) (fs.Object, error) {
	onSFTP, ok := f.(*sftp.Fs)
	if !ok {
		return f.NewObject(ctx, remote)
	}
	c, err := getSFTPConnection(onSFTP, ctx)
	if err != nil {
		return nil, fmt.Errorf("stat: %w", err)
	}
	client, giveBack := c.sftpClient, lend(ctx, onSFTP, c)
	info, err := client.Stat(pathOnSFTP(onSFTP, remote))
	giveBack(err)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, fs.ErrorObjectNotFound
	case err != nil:
		return nil, fmt.Errorf("stat failed: %w", err)
	case info.IsDir():
		return nil, fs.ErrorIsDir
	}
	return newSFTPObject(onSFTP, remote, info), nil
}

// newSFTPObject returns what rclone makes of a file on an SFTP server.
func newSFTPObject(f *sftp.Fs, remote string, info os.FileInfo) *sftp.Object {
	o := &sftp.Object{}
	value := reflect.ValueOf(o).Elem()
	*(**sftp.Fs)(value.FieldByName("fs").Addr().UnsafePointer()) = f
	*(*string)(value.FieldByName("remote").Addr().UnsafePointer()) = remote
	if saysMode(info) {
		info = usable{info}
	}
	describeSFTPObject(o, info)
	return o
}

// usable describes a file whose mode the server has said. Later nobody could tell a mode of 0 from none.
type usable struct{ os.FileInfo }

func (i usable) Mode() os.FileMode {
	mode := i.FileInfo.Mode()
	return mode.Type() | os.FileMode(shownMode(mode))
}

// SFTPFile is a file on an SFTP server that is open to read it. It stays the same file, also if another one gets its name.
type SFTPFile struct {
	*pkgsftp.File
	ctx      context.Context // of the call, for the limits
	path     string
	size     int64           // as the server has said it, if it is known
	giveBack func(err error) // the connection
}

// OpenOnSFTP opens a file on an SFTP server. The caller has to call Done. For all other backends the error is
// errors.ErrUnsupported.
//
// Until then the connection belongs to the caller. rclone gives it to others while it reads a file: if the disk with that file
// says nothing any more, neither do the answers to their requests come, because a server keeps to the order of the requests.
// Only a connection that is allowed to be the only one is shared, or nobody could look into a folder while somebody reads.
func (b *Backend) OpenOnSFTP(ctx context.Context, path string) (*SFTPFile, error) {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	path, err := b.Path(path)
	if err != nil {
		return nil, err
	}
	return openOnSFTP(ctx, f, path)
}

func openOnSFTP(ctx context.Context, f *sftp.Fs, path string) (*SFTPFile, error) {
	c, err := getSFTPConnection(f, ctx)
	if err != nil {
		return nil, err
	}
	file := &SFTPFile{ctx: ctx, path: path, giveBack: lend(ctx, f, c)}
	if file.File, err = c.sftpClient.Open(pathOnSFTP(f, path)); err != nil {
		file.giveBack(err)
		return nil, err
	}
	if reflect.ValueOf(f).Elem().FieldByName("opt").FieldByName("Connections").Int() == 1 {
		done := keepOpen(f)
		file.giveBack(nil)
		unhook := cutIfSilent(ctx, c)
		file.giveBack = func(error) { unhook(); done() }
	}
	return file, nil
}

// endsWithin is how long a server has to answer the last requests when nobody wants to know the answers any more.
const endsWithin = 5 * time.Second

// lend returns the function that gives a connection back. If that has not happened soon after the end of ctx, the connection is
// cut. Otherwise a request about a dead disk of a healthy server would wait for as long as the engine runs, because the server
// still answers the questions whether it is there. After some hundreds of them, the runtime would refuse all others.
func lend(ctx context.Context, f *sftp.Fs, c *sftpConn) (giveBack func(err error)) {
	var mu sync.Mutex
	isBack, isCut := false, false
	cut := func() {
		mu.Lock()
		defer mu.Unlock()
		if !isBack {
			isCut = true
			c.cut()
		}
	}
	unhook := context.AfterFunc(ctx, func() { time.AfterFunc(endsWithin, cut) })
	return func(err error) {
		if IsAnswerOfSFTP(err) {
			err = nil // so the connection works
		} else if err != nil {
			// rclone would ask this as well, but when nobody can cut the connection any more.
			late := time.AfterFunc(endsWithin, cut)
			if _, err = c.sftpClient.Getwd(); err != nil {
				cut() // or rclone would wait for the server once more
			}
			late.Stop()
		}
		unhook()
		mu.Lock()
		isBack = true
		if isCut {
			err = net.ErrClosed // or rclone would keep it
		}
		mu.Unlock()
		putSFTPConnection(f, &c, err)
	}
}

// silentTogether is how long a server has to be silent before a connection is cut that others use as well. That is longer than a disk
// needs to start, and shorter than a program waits for an answer.
const silentTogether = 20 * time.Second

// looksTogether is how often the answers are counted meanwhile. The silence begins with the last answer, and one can still come right after
// the end of a file. Counted only once in 20 seconds, that one made it 40, and whoever waited for the connection got an error before.
const looksTogether = silentTogether / 10

type sharedSFTP interface {
	answers() uint32
	probe()
	cut()
}

func (c *sftpConn) probe() { _, _ = c.sftpClient.Getwd() }

// Getwd has no cancellation. A stalled probe belongs to the connection, even if the file that started it has closed.
var sftpProbes sync.Map // sharedSFTP -> struct{}

// cutIfSilent is lend for a file whose connection others use at the same time. After the end of ctx, the connection is cut as soon as the
// server has answered nobody on it for a while, and not even the question whether it is there. Then nobody else gets anything there either.
func cutIfSilent(ctx context.Context, c sharedSFTP) (done func()) {
	isDone := make(chan struct{})
	var finish sync.Once // the file can close between the timeout and the last check
	unhook := context.AfterFunc(ctx, func() {
		answers, silent := c.answers(), time.Duration(0)
		for {
			select {
			case <-isDone:
				return
			default:
			}
			if _, pending := sftpProbes.LoadOrStore(c, struct{}{}); !pending {
				go func() {
					defer sftpProbes.Delete(c)
					c.probe()
				}()
			}
			select {
			case <-isDone:
				return
			case <-time.After(looksTogether):
			}
			before := answers
			if answers = c.answers(); answers != before {
				silent = 0
			} else if silent += looksTogether; silent >= silentTogether {
				finish.Do(c.cut)
				return
			}
		}
	})
	return func() {
		unhook()
		finish.Do(func() { close(isDone) })
	}
}

// Describe returns what the server says about the open file.
func (f *SFTPFile) Describe() (wire.Entry, error) {
	info, err := f.Stat()
	if err != nil {
		return wire.Entry{}, err
	}
	entry := withRawPath(wire.Entry{Name: f.path[strings.LastIndex(f.path, "/")+1:], Path: f.path, Kind: wire.Special})
	switch mode := info.Mode(); {
	case mode.IsDir():
		entry.Kind = wire.Folder
	case mode.IsRegular():
		f.size = info.Size()
		size := f.size
		entry.Kind, entry.Size = wire.File, &size
		if saysMode(info) {
			entry.Mode = shownMode(mode)
		}
	}
	t := info.ModTime().UTC() // also the beginning of 1970, see EntryOf
	entry.MTime = &t
	return entry, nil
}

// ReadAt is that of the library, for which an answer with less than it has asked for is the end of the file. But if the option chunk_size is
// more than a server knows, every answer is like that. OpenSSH sends at most 255 KiB.
func (f *SFTPFile) ReadAt(p []byte, at int64) (n int, err error) {
	for n < len(p) {
		more, err := f.File.ReadAt(p[n:], at+int64(n))
		if n += more; more == 0 {
			return n, err
		}
		if err := takeTurn(f.ctx, pace.Down, more); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// WriteTo is that of the library, which asks for many parts at once. After an answer with less than it has asked for, it goes on with the
// next part, or takes that for the end of the file, and the rest of the part is missing. From there on, this one asks for one small part
// after the other.
func (f *SFTPFile) WriteTo(to io.Writer) (written int64, err error) {
	from, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	w := &withoutGaps{to: to, file: f.File, at: from, ctx: f.ctx}
	_, err = f.File.WriteTo(w)
	if hasGap := errors.Is(err, errGap) || err == nil && w.at < f.size; !hasGap {
		return w.at - from, err
	}
	written, err = io.CopyBuffer(to, io.NewSectionReader(f, w.at, math.MaxInt64-w.at), make([]byte, 32<<10))
	return w.at - from + written, err
}

var errGap = errors.New("the server has sent less than it was asked for")

// withoutGaps takes only what comes right after the bytes before it.
type withoutGaps struct {
	to   io.Writer
	file *pkgsftp.File
	at   int64
	ctx  context.Context
}

func (w *withoutGaps) Write(p []byte) (int, error) {
	if end := reflect.ValueOf(w.file).Elem().FieldByName("offset").Int(); end != w.at+int64(len(p)) {
		return 0, errGap
	}
	written := 0
	for written < len(p) { // with a slow limit, all of it at once would look like a server that says nothing
		part := p[written:min(len(p), written+min(pace.In(w.ctx).Piece(pace.Down), len(p)))]
		if err := takeTurn(w.ctx, pace.Down, len(part)); err != nil {
			return written, err
		}
		n, err := w.to.Write(part)
		written, w.at = written+n, w.at+int64(n)
		if err != nil {
			return written, err
		}
	}
	return written, nil
}

// Done closes the file. err is what has ended the reading, or nil.
func (f *SFTPFile) Done(err error) {
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	f.giveBack(err)
}

// sftpConn has the fields of a connection in the pool of rclone (backend/sftp/sftp.go). rclone hides them and these methods. A
// test fails when they change.
type sftpConn struct {
	sshClient  [2]uintptr // an interface that rclone has only inside, see cut
	sftpClient *pkgsftp.Client
	err        chan error
}

// cut ends the connection without a word to the server, for whose answer rclone would wait. A program of the user that makes the
// connection is left alone.
func (c *sftpConn) cut() {
	pool, _ := reflect.TypeFor[sftp.Fs]().FieldByName("pool")
	client := reflect.NewAt(pool.Type.Elem().Elem(), unsafe.Pointer(c)).Elem().FieldByName("sshClient").Elem()
	if server := client.FieldByName("srv"); server.IsValid() {
		_ = (*ssh.Client)(server.UnsafePointer()).Close()
	}
}

// answers returns how many requests the server has answered over the connection: the library numbers them, and keeps those that wait.
func (c *sftpConn) answers() uint32 {
	client := reflect.ValueOf(c.sftpClient).Elem()
	conn := client.FieldByName("clientConn")
	mu := (*sync.Mutex)(conn.FieldByName("Mutex").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	return atomic.LoadUint32((*uint32)(client.FieldByName("nextid").Addr().UnsafePointer())) - uint32(conn.FieldByName("inflight").Len())
}

//go:linkname getSFTPConnection github.com/rclone/rclone/backend/sftp.(*Fs).getSftpConnection
func getSFTPConnection(f *sftp.Fs, ctx context.Context) (*sftpConn, error)

// putSFTPConnection gives a connection back. If err is not one of the usual answers, rclone tries the connection first, and closes
// it if it is dead.
//
//go:linkname putSFTPConnection github.com/rclone/rclone/backend/sftp.(*Fs).putSftpConnection
func putSFTPConnection(f *sftp.Fs, c **sftpConn, err error)

// RemoveOnSFTP sends one request to remove a file. Every server that somebody has read deletes a link itself
// then, and never what it leads to. The method of the library asks for a folder next if the server refuses,
// and there some follow links.
func RemoveOnSFTP(c *pkgsftp.Client, path string) error { return removeFile(c, path) }

//go:linkname removeFile github.com/pkg/sftp.(*Client).removeFile
func removeFile(c *pkgsftp.Client, path string) error

// askSFTP describes something without following a link, and returns the connection that has answered. The
// caller has to call keepOpen before. If there is no connection, there is an error and no client.
func askSFTP(ctx context.Context, f *sftp.Fs, name string) (*pkgsftp.Client, os.FileInfo, error) {
	for range 10 {
		if client := openClient(f); client != nil {
			info, err := client.Lstat(pathOnSFTP(f, name))
			if err == nil || IsAnswerOfSFTP(err) {
				return client, info, err
			}
			// The connection was lost. rclone takes it out of the pool and opens another one.
		}
		// See lstatOnSMB.
		if _, err := f.NewObject(ctx, name); err != nil && !errors.Is(err, fs.ErrorObjectNotFound) && !errors.Is(err, fs.ErrorIsDir) {
			return nil, nil, err
		}
	}
	return nil, nil, wire.Errorf(wire.CodeRemoteError, "cannot tell whether %q exists: all connections to the server are in use", name)
}

// IsAnswerOfSFTP reports whether an error of the SFTP library is the answer of the server to one request, so
// that the connection still works.
func IsAnswerOfSFTP(err error) bool {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return true
	}
	var status *pkgsftp.StatusError
	return errors.As(err, &status) && status.FxCode() != pkgsftp.ErrSSHFxNoConnection && status.FxCode() != pkgsftp.ErrSSHFxConnectionLost
}

// pathOnSFTP returns the path that the server knows for a path in the connection.
func pathOnSFTP(f *sftp.Fs, name string) string {
	value := reflect.ValueOf(f)
	return path.Join(value.Elem().FieldByName("absRoot").String(), encodingOf(value).FromStandardPath(name))
}

// openClient returns one of the connections that rclone keeps open, or nil. Several calls can use it at the
// same time.
func openClient(f *sftp.Fs) *pkgsftp.Client {
	value := reflect.ValueOf(f).Elem()
	mu := (*sync.Mutex)(value.FieldByName("poolMu").Addr().UnsafePointer())
	mu.Lock()
	defer mu.Unlock()
	pool := value.FieldByName("pool")
	if pool.Len() == 0 {
		return nil
	}
	return clientIn(pool.Index(pool.Len() - 1))
}

// clientIn returns the client in a connection of rclone.
func clientIn(connection reflect.Value) *pkgsftp.Client {
	return (*pkgsftp.Client)(connection.Elem().FieldByName("sftpClient").UnsafePointer())
}

// keepOpen keeps rclone from closing its connections until done is called, although nobody has borrowed the
// one that openClient returns. rclone does the same while it reads a file: it counts the sessions
// (backend/sftp/sftp.go:989).
func keepOpen(f *sftp.Fs) (done func()) {
	sessions := (*atomic.Int32)(reflect.ValueOf(f).Elem().FieldByName("sessions").Addr().UnsafePointer())
	sessions.Add(1)
	return func() { sessions.Add(-1) }
}
