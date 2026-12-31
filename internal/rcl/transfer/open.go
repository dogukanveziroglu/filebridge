package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/textproto"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/pace"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/http"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/fs"
)

var _ volume.Files = (*Files)(nil)

// mostDropped is how much of a file is read in vain, if the server only sends it from its start.
const mostDropped = 64 << 20

var (
	errIsAnother = wire.Errorf(wire.CodeChanged, "the file is another one by now than the one that was listed")
	errTooLong   = wire.Errorf(wire.CodeRemoteError, "the file has more bytes than the server says")
	errNothing   = wire.Errorf(wire.CodeRemoteTimeout, "the server has sent nothing for %d seconds", int(silentFor.Seconds()))
	errNoMiddle  = wire.Errorf(wire.CodeRemoteError, "this server sends a file only from its start, and the place is more than %s behind it", units.Size(mostDropped))
)

func endedEarly(missing int64, err error) error {
	const text = "the file has ended %d bytes too early"
	if errors.Is(err, errIsAnother) {
		return errIsAnother
	}
	if err == nil || errors.Is(err, io.EOF) { // which would look like the end of an FTP connection
		return wire.Errorf(wire.CodeRemoteError, text, missing)
	}
	return fmt.Errorf(text+": %w", missing, err)
}

// Open implements volume.Files.
func (t *Files) Open(ctx context.Context, at wire.Location, seen wire.Entry, from int64) (volume.Stream, wire.Entry, error) {
	life, stop := context.WithCancelCause(context.WithoutCancel(ctx))
	// Nobody waits for longer. But rclone would go on over FTP, and for as long keep a connection that others need.
	ctx, cancel := context.WithTimeoutCause(ctx, silentFor, errNothing)
	defer cancel()
	s := newStream(stop, t.restsAfter)
	if !t.takesOver(at, opening{life, seen, from, s}) {
		go func() {
			err := t.runtime.UseSoon(life, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
				return t.read(ctx, b, at, opening{life, seen, from, s})
			})
			s.end(err) // it has an end already if there is no error
			stop(nil)
		}()
	}
	select {
	case <-s.begun:
	case <-s.rests:
	case <-ctx.Done():
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.begun:
		return s, s.now, nil
	default:
	}
	if s.err == nil {
		s.endLocked(t.runtime.Clean(context.Cause(ctx)))
		stop(context.Cause(ctx))
	}
	return nil, s.now, s.err
}

// opening is a call of Open.
type opening struct {
	life context.Context // ends with the stream
	seen wire.Entry
	from int64
	*stream
}

// read fills a stream. It returns nil when the stream has ended in a good way.
func (t *Files) read(ctx context.Context, b *rcl.Backend, at wire.Location, o opening) error {
	f, now, err := openFile(ctx, b, at.Path)
	if err != nil {
		return whyNot(ctx, b, at.Path, o, err)
	}
	t.hasAnswered(at.Connection)
	onSFTP, staysOpen := f.(*sftpFile)
	for {
		o.learn(now)
		if err = errIsAnother; now.Kind == wire.File && now.Size != nil && o.seen.Size != nil && isSeen(b, now, o.seen) {
			err = fillStream(ctx, f, o.from, *now.Size, o.stream)
			break
		}
		if !staysOpen || now.Kind != wire.File || !onSFTP.isDescribed(ctx, o.seen) {
			break
		}
		next, isNext := t.hold(ctx, b, at, now, o)
		if !isNext {
			f.close(nil)
			return nil
		}
		o = next
		was := now
		if now, err = onSFTP.look(o.seen); err != nil {
			break
		}
		isIt := isSeen(b, now, o.seen)
		if isIt && o.seen.Size != nil && *o.seen.Size != *was.Size { // somebody has seen more than this file had
			isIt = onSFTP.isDescribed(ctx, was)
		}
		if !isIt { // another one has got the name since then
			f.close(nil)
			if f, now, err = openFile(ctx, b, at.Path); err != nil {
				return whyNot(ctx, b, at.Path, o, err)
			}
			onSFTP, staysOpen = f.(*sftpFile)
		}
	}
	if errors.Is(err, volume.ErrRests) {
		o.stop(volume.ErrRests) // so that the connection is cut if the server does not answer the close, see rcl.OpenOnSFTP
	}
	f.close(err)
	if err == nil || errors.Is(err, volume.ErrRests) {
		return nil
	}
	return whyNot(ctx, b, at.Path, o, err)
}

// held is a file that is open, and where the next Open for it goes.
type held struct {
	b     *rcl.Backend
	now   wire.Entry
	comes chan opening
}

// hold says that a file is another one than somebody was shown, and keeps it open for a moment for the next Open, which comes at once: the kernel looks
// once more by itself. A log into which somebody writes all the time would be another one again by then. But the open file is the same one
// for certain, see isDescribed, and what has become longer still has the content that was promised.
func (t *Files) hold(ctx context.Context, b *rcl.Backend, at wire.Location, now wire.Entry, o opening) (next opening, isNext bool) {
	comes := make(chan opening, 1)
	t.mu.Lock()
	_, isHeld := t.held[at]
	if !isHeld {
		t.held[at] = held{b, now, comes}
	}
	t.mu.Unlock()
	o.end(errIsAnother)
	if isHeld {
		return next, false
	}
	defer rcl.Pause(ctx)()
	timer := time.NewTimer(t.holdsFor)
	defer timer.Stop()
	select {
	case next = <-comes:
	case <-ctx.Done():
	case <-timer.C:
	}
	if next.stream == nil {
		t.mu.Lock()
		isMine := t.held[at].comes == comes // somebody can just have taken this one, and another call hold the file since then
		if isMine {
			delete(t.held, at)
		}
		t.mu.Unlock()
		if isMine {
			return next, false
		}
		next = <-comes // at the same moment
	}
	o.passOn(next.stream)
	if ctx.Err() != nil { // then the call can have ended for the stream before
		next.end(t.runtime.Clean(context.Cause(ctx)))
	}
	context.AfterFunc(next.life, func() { o.stop(context.Cause(next.life)) })
	return next, true
}

// takesOver gives an Open to the call that has the file open already, if there is one. What somebody was shown can be from a list that is
// newer than this call, but not from an older one: nobody knows whether that was the same file.
func (t *Files) takesOver(at wire.Location, o opening) bool {
	t.mu.Lock()
	h, isHeld := t.held[at]
	isHeld = isHeld && (isSame(h.b.Fs, o.seen, h.now) || isLonger(o.seen, h.now)) &&
		t.runtime.IsCurrent(at.Connection, h.b) // a changed connection can lead to another server
	if isHeld {
		delete(t.held, at)
	}
	t.mu.Unlock()
	if isHeld {
		h.comes <- o
	}
	return isHeld
}

// opensWithin is how long an open, or a file that has to be read at once, waits for a limit. After that it goes on without: the program has an
// error after 30 seconds, and the file and its server would count as silent for everybody. Tests change it.
var opensWithin = 8 * time.Second

// firstPart is volume.FirstPart, or less if that would take much longer than a second or two with the limits of this moment.
func firstPart(ctx context.Context) int64 {
	const least = 4 << 10
	likely := pace.In(ctx).Likely(pace.Down)
	if likely >= volume.FirstPart {
		return volume.FirstPart
	}
	return max(likely/least*least, least)
}

// fillStream puts a file into a stream, from a position on.
func fillStream(ctx context.Context, f file, from, size int64, s *stream) error {
	if from < 0 || from > size {
		return wire.Errorf(wire.CodeInternal, "a file with %d bytes has no byte %d", size, from)
	}
	end := min(from+firstPart(ctx), size)
	calm := pace.In(ctx).Hurry(opensWithin)
	defer calm()
	first, err := f.part(ctx, from, end)
	if err != nil {
		return err
	}
	s.begin(first)
	calm()
	if end < size {
		if err := s.isWanted(ctx); err != nil {
			return err
		}
		if err := f.rest(ctx, end, &inTurn{stream: s, ctx: ctx, left: size - end}); err != nil {
			return err
		}
	}
	s.end(io.EOF) // before the file is closed, for which the server can take its time
	return nil
}

// whyNot explains an error by a look at the file. If it is another one by now, or gone, that is the reason.
func whyNot(ctx context.Context, b *rcl.Backend, path string, o opening, err error) error {
	switch b.CodeOf(err) {
	case wire.CodeRemoteError, wire.CodeRemoteDenied, wire.CodeChanged:
	default: // nobody can look now, and a wrong password must not be sent once more
		return err
	}
	if ctx.Err() != nil {
		return err
	}
	rcl.Progress(ctx)
	now, lookErr := b.Look(ctx, path)
	if lookErr == nil && now.Kind == wire.File {
		now, lookErr = describe(ctx, b, path, nil, now)
	}
	if lookErr != nil {
		if code := b.CodeOf(lookErr); code == wire.CodePathNotFound || code.Retryable() {
			return lookErr
		}
		if errors.Is(err, os.ErrNotExist) { // the name was away and is back, so it has another file, which nobody has seen yet
			o.learn(wire.Entry{})
			return errIsAnother
		}
		return err
	}
	if now.Kind != wire.File || !isSeen(b, now, o.seen) {
		o.learn(now)
		return errIsAnother
	}
	return err
}

// isSeen reports whether a file can be the version that somebody was shown. seen is a line of a list, or what an open has said about the
// file. Only the second one has both times, so nobody takes a minute of a list for an exact time.
func isSeen(b *rcl.Backend, now, seen wire.Entry) bool {
	if seen.Listed == nil && seen.MTime != nil && now.Listed != nil {
		// For files that are older than half a year, FTP servers list only the day.
		if at := *seen.MTime; at.Equal(*now.Listed) || at.Equal(now.Listed.Truncate(24*time.Hour)) {
			now.MTime = seen.MTime
		}
	}
	return isSame(b.Fs, now, seen)
}

// Whole implements volume.Files.
func (t *Files) Whole(ctx context.Context, at wire.Location, most int64) ([]byte, wire.Entry, error) {
	var content []byte
	var now wire.Entry
	err := t.useSoon(ctx, at.Connection, func(ctx context.Context, b *rcl.Backend) error {
		var f *foundFile
		err := b.AskAgain(ctx, func() (err error) {
			f, err = findFile(ctx, b, at.Path)
			return err
		})
		if err != nil {
			return err
		}
		rcl.Patience(ctx, 2*time.Minute) // the service can have to make the file first
		defer pace.In(ctx).Hurry(opensWithin)()
		defer func() { f.close(err) }()
		if f.in, err = f.whole(ctx); err != nil {
			return err
		}
		if content, err = io.ReadAll(io.LimitReader(alive{ctx, f.in}, most+1)); err != nil {
			return err
		}
		if err = f.stop(); err != nil && f.ftp != nil {
			return err
		}
		size := int64(len(content))
		switch now = f.now; {
		case size > most:
			return volume.ErrTooLarge
		case now.Size != nil && *now.Size != size:
			return errIsAnother
		}
		now.Size = &size
		return f.isStillThere(ctx)
	})
	switch {
	case errors.Is(err, volume.ErrTooLarge):
		return nil, wire.Entry{}, volume.ErrTooLarge
	case err != nil:
		return nil, wire.Entry{}, err // fn may still be running
	}
	return content, now, nil
}

// Small is rcl.Backend.SmallFiles for some files of one connection.
func (t *Files) Small(ctx context.Context, connection string, paths []string, most int64) (contents [][]byte, err error) {
	err = t.useSoon(ctx, connection, func(ctx context.Context, b *rcl.Backend) error {
		found, err := b.SmallFiles(ctx, paths, most)
		if err == nil {
			contents = found
		}
		return err
	})
	if err != nil {
		return nil, err // and nobody looks at what a call that is still running makes
	}
	return contents, nil
}

// file is a file that is being read, in the version that openFile has returned. The errors say what the server does wrong, or that
// it is another file by now.
type file interface {
	// part returns what is between two positions, after it was proven that it is that.
	part(ctx context.Context, from, to int64) ([]byte, error)
	// rest writes what comes after the last part.
	rest(ctx context.Context, from int64, to *inTurn) error
	close(err error)
}

func openFile(ctx context.Context, b *rcl.Backend, path string) (f file, now wire.Entry, err error) {
	err = b.AskAgain(ctx, func() error {
		open, err := b.OpenOnSFTP(ctx, path)
		isOther := errors.Is(err, errors.ErrUnsupported)
		if err == nil {
			if now, err = open.Describe(); err == nil {
				rcl.Progress(ctx)
				f = &sftpFile{SFTPFile: open, b: b, now: now}
				return nil
			}
			open.Done(err)
			isOther = rcl.IsAnswerOfSFTP(err) // a few servers say nothing about an open file
		}
		if !isOther {
			return err
		}
		found, err := findFile(ctx, b, path)
		if err == nil {
			f, now = found, found.now
		}
		return err
	})
	return f, now, err
}

// sftpFile is a file on an SFTP server.
type sftpFile struct {
	*rcl.SFTPFile
	b     *rcl.Backend
	now   wire.Entry
	first []byte // the last part, which begins at from
	from  int64
}

func (f *sftpFile) close(err error) { f.Done(err) }

// look returns what the server says about the open file. If it has only become longer since somebody has seen it, it is still that one.
func (f *sftpFile) look(seen wire.Entry) (wire.Entry, error) {
	now, err := f.Describe()
	if err != nil {
		return now, err
	}
	if f.now = now; isLonger(now, seen) {
		now.Size, now.MTime = seen.Size, seen.MTime
	}
	return now, nil
}

// isDescribed reports whether the server has just described this open file, which is another one than somebody was shown. Many servers look for the name
// once more when they are asked for an open file, such as all that are made with the package sftp of Go. If somebody has replaced it since it was opened,
// they describe the new file, and this is still the old one. The old one has another size, so it does not end where the server says. If both have
// the same size, nobody can tell.
func (f *sftpFile) isDescribed(ctx context.Context, seen wire.Entry) bool {
	if f.now.Size == nil || seen.Size == nil || *f.now.Size == *seen.Size {
		return false
	}
	size := *f.now.Size
	last := min(size, 1)
	n, err := f.ReadAt(make([]byte, last+1), size-last)
	if err != nil && !errors.Is(err, io.EOF) || int64(n) < last {
		return false
	}
	rcl.Progress(ctx)
	if int64(n) == last {
		return true
	}
	// It goes on there. If that is more than somebody was shown, it is not the old one, so somebody is writing into it. Then it reaches as far as the
	// server says now. Otherwise the name can have got a third file.
	if size < *seen.Size {
		return false
	}
	now, err := f.Describe()
	if err != nil || now.Size == nil || *now.Size <= size {
		return false
	}
	n, _ = f.ReadAt(make([]byte, 1), *now.Size-1)
	return n == 1
}

// isLonger reports whether somebody can have added something to a file, and done nothing else. An empty one is not meant: programs
// would copy it without any content, and nothing would say that there is more.
func isLonger(now, seen wire.Entry) bool {
	return now.Size != nil && seen.Size != nil && *now.Size > *seen.Size && *seen.Size > 0 &&
		now.MTime != nil && seen.MTime != nil && !now.MTime.Before(*seen.MTime)
}

// isStillThere returns nil if the file has not changed since the last look. If it has only become longer, the last part has to be the
// same one too: most programs that write a file anew begin at its start.
func (f *sftpFile) isStillThere(ctx context.Context) error {
	was := f.now
	now, err := f.look(was)
	if err != nil {
		return err
	}
	rcl.Progress(ctx)
	if !isSame(f.b.Fs, now, was) {
		return errIsAnother
	}
	if !isLonger(f.now, was) {
		return nil
	}
	again, err := f.read(ctx, f.from, f.from+int64(len(f.first)))
	if err == nil && !bytes.Equal(again, f.first) {
		return errIsAnother
	}
	return err
}

func (f *sftpFile) read(ctx context.Context, from, to int64) ([]byte, error) {
	defer rcl.Progress(ctx)
	part := make([]byte, to-from)
	if n, err := f.ReadAt(part, from); int64(n) < to-from {
		return nil, endedEarly(to-from-int64(n), err)
	}
	return part, nil
}

func (f *sftpFile) part(ctx context.Context, from, to int64) ([]byte, error) {
	if from == to {
		defer rcl.Progress(ctx)
		// Some systems have files that are made when somebody reads them, and say that these are empty.
		if n, err := f.ReadAt(make([]byte, 1), from); n > 0 && from == 0 {
			return nil, errTooLong
		} else if n == 0 && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return nil, nil
	}
	part, err := f.read(ctx, from, to)
	if err != nil {
		return nil, err
	}
	f.first, f.from = part, from
	return part, f.isStillThere(ctx) // somebody can have written into it since it was opened
}

func (f *sftpFile) rest(ctx context.Context, from int64, to *inTurn) error {
	// The first part can be from a moment ago, and most programs write into a file while it has its name.
	if err := f.isStillThere(ctx); err != nil {
		return err
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return err
	}
	w := &toStream{ctx: ctx, to: to}
	_, err := f.WriteTo(w)
	switch {
	case w.last != nil:
		if err := f.isStillThere(ctx); err != nil {
			return err
		}
		_, err := to.Write(w.last)
		return err
	case errors.Is(err, volume.ErrRests):
		return volume.ErrRests
	}
	return endedEarly(to.left, err)
}

// toStream is an inTurn for what has just come from the server. It keeps the last bytes: they have to wait until somebody has seen that the
// file is still the same one.
type toStream struct {
	ctx  context.Context
	to   *inTurn
	last []byte
}

func (w *toStream) Write(p []byte) (int, error) {
	rcl.Progress(w.ctx)
	if int64(len(p)) < w.to.left {
		return w.to.Write(p)
	}
	w.last = bytes.Clone(p[:w.to.left])
	return len(w.last), io.ErrShortWrite
}

// alive tells the runtime of everything that comes from the server.
type alive struct {
	ctx context.Context
	io.Reader
}

func (a alive) Read(p []byte) (int, error) {
	n, err := a.Reader.Read(p)
	if n > 0 {
		rcl.Progress(a.ctx)
	}
	return n, err
}

// foundFile is a file of any backend. Each request uses the name, so even a whole file can be another one by the time it arrives.
type foundFile struct {
	b    *rcl.Backend
	path string
	o    fs.Object
	ftp  *rcl.FTPFile // in place of o, on an FTP server that describes one file
	now  wire.Entry
	// stamp is that of o, and hasHash whether a hash is a part of it.
	stamp   string
	hasHash bool
	// in has what comes after the last part, if the server has sent more than it was asked for.
	in io.ReadCloser
	// isRunning says that a program gets the content while it comes, see underLens.
	isRunning atomic.Bool
}

// underLens is what a lens reads from, in place of the object that it has found. chunker and compress ask for each part of a file only when
// somebody has read what is before it, and by its name. So the file is looked at once more for each of them, or a program would get the
// end of another one. If nobody can ask the server while a part comes, that has to be before.
type underLens struct {
	fs.Object
	file  *foundFile
	size  int64        // before the first part: rclone takes the size of an answer for that of the file if the server does not say more
	leave func() error // ends the last part
}

func (o *underLens) UnWrap() fs.Object { return o.Object }

func (o *underLens) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	isRunning, isSingle := o.file.isRunning.Load(), o.file.isSingle()
	if isSingle && o.leave != nil {
		_ = o.leave() // compress would do that after this call, which could wait for the same connection
	}
	if isRunning && isSingle {
		if err := o.file.isStillThere(ctx); err != nil {
			return nil, err
		}
	}
	if _, isPage := o.Object.(*http.Object); isPage {
		fs.FixRangeOption(options, o.size) // a lens can leave the end of a part out, and then nobody knows how long the answer has to be
	}
	in, err := rcl.OpenAlone(ctx, o.Object, options...)
	if err != nil {
		return nil, err
	}
	if isRunning && !isSingle {
		if err := o.file.isStillThere(ctx); err != nil {
			_ = in.Close()
			return nil, err
		}
	}
	o.leave = sync.OnceValue(in.Close)
	return joined{in, closer(o.leave)}, nil
}

type closer func() error

func (c closer) Close() error { return c() }

func findFile(ctx context.Context, b *rcl.Backend, path string) (*foundFile, error) {
	onFTP, now, err := b.OpenOnFTP(ctx, path)
	if err == nil {
		rcl.Progress(ctx)
		return &foundFile{b: b, path: path, ftp: onFTP, now: now}, nil
	} else if !errors.Is(err, errors.ErrUnsupported) {
		return nil, err
	}
	o, now, err := b.Find(ctx, path)
	if err != nil {
		return nil, err
	}
	rcl.Progress(ctx)
	f := &foundFile{b: b, path: path, o: o}
	if f.now, err = describe(ctx, b, path, o, now); err != nil {
		return nil, err
	}
	f.stamp, _, f.hasHash = stamp(ctx, b, o)
	rcl.Below(o, func(o fs.Object) fs.Object { return &underLens{Object: o, file: f, size: o.Size()} })
	return f, nil
}

// describe adds the time to what a list says about a file, or about an object if there is one. For a store that is when it has got the
// object: another upload changes that, but can keep the time of the file.
func describe(ctx context.Context, b *rcl.Backend, path string, o fs.Object, now wire.Entry) (wire.Entry, error) {
	switch {
	case now.MTime != nil:
	case !isFTP(b):
		if now.MTime = now.Listed; now.MTime == nil && o != nil {
			now.MTime = b.EntryOf(ctx, o, path).MTime
		}
	default:
		at, err := b.TimeOnFTP(ctx, path)
		if _, isDirect := b.Fs.(*ftp.Fs); at == nil && err == nil && !isDirect && o != nil {
			at = b.EntryOf(ctx, o, path).MTime
		}
		now.MTime = at
		return now, err
	}
	return now, nil
}

func (f *foundFile) close(err error) {
	switch {
	case f.in != nil:
		err = f.stop() // says whether the connection still works
	case errors.Is(err, volume.ErrRests), errors.Is(err, errClosed), errors.Is(err, errIsAnother):
		err = nil
	}
	if f.ftp != nil {
		f.ftp.Done(err)
	}
}

// stop ends what the server still sends.
func (f *foundFile) stop() (err error) {
	if f.in != nil {
		err = f.in.Close()
		f.in = nil
	}
	return err
}

func (f *foundFile) whole(ctx context.Context) (io.ReadCloser, error) {
	if f.ftp != nil {
		return f.ftp.Open(0)
	}
	return f.alone(ctx)
}

// alone asks for the content of a file that was found. That can go over another connection than the question before, and also meet one that
// had ended.
func (f *foundFile) alone(ctx context.Context, options ...fs.OpenOption) (in io.ReadCloser, err error) {
	err = f.b.AskAgain(ctx, func() error {
		in, err = rcl.OpenAlone(ctx, f.o, options...)
		return err
	})
	return in, err
}

// open asks for the content from a position on, to before another one.
func (f *foundFile) open(ctx context.Context, from, to int64) (io.ReadCloser, error) {
	if from == 0 && to == *f.now.Size {
		return f.whole(ctx)
	}
	if from > 0 {
		if canJump, err := f.canJump(ctx); err != nil {
			return nil, err
		} else if !canJump {
			return nil, fs.ErrorRangeIgnored
		}
	}
	return f.ask(ctx, from, to)
}

// ask is open without a doubt whether the server begins there.
func (f *foundFile) ask(ctx context.Context, from, to int64) (io.ReadCloser, error) {
	if f.ftp != nil {
		in, err := f.ftp.Open(from)
		if err != nil || to == *f.now.Size { // then it has to end there by itself
			return in, err
		}
		return joined{io.LimitReader(in, to-from), in}, nil
	}
	last := to - 1
	if to == *f.now.Size && isFTP(f.b) {
		last = -1 // or rclone cuts off what is too much, which nobody sees then
	}
	return f.alone(ctx, &fs.RangeOption{Start: from, End: last})
}

// canJump reports whether the server sends a file from the place that it is told. One for FTP can say so and send the start of the file
// all the same, and nothing in its answer shows that. So before the first jump, it is asked for the last byte of the file, and has to
// send one and not all of them.
func (f *foundFile) canJump(ctx context.Context) (bool, error) {
	if !isFTP(f.b) {
		return true, nil
	}
	server := fs.Info(f.b.Fs)
	if f.o != nil {
		server = fs.UnWrapObject(f.o).Fs()
	}
	if canJump, isKnown := f.b.Jumps.Load(server); isKnown {
		return canJump.(bool), nil
	}
	learns := func(canJump bool) (bool, error) {
		if _, isOne := server.(*ftp.Fs); isOne { // and not one of several, of which nobody can say which it is
			f.b.Jumps.Store(server, canJump)
		}
		return canJump, nil
	}
	size := *f.now.Size
	in, err := f.ask(ctx, size-1, size)
	if refusal := (*textproto.Error)(nil); errors.As(err, &refusal) && refusal.Code/10 == 50 {
		return learns(false) // it does not know the command
	} else if err != nil {
		if f.b.CodeOf(err) == wire.CodeRemoteError { // as for a lens, for which the start of a file in the middle makes no sense
			return false, nil
		}
		return false, err
	}
	n, err := io.ReadFull(alive{ctx, in}, make([]byte, 2))
	if closeErr := in.Close(); closeErr != nil && f.ftp != nil {
		return false, closeErr
	}
	switch {
	case n == 1 && errors.Is(err, io.ErrUnexpectedEOF):
		return learns(true)
	case n < 2:
		return false, endedEarly(int64(1-n), err)
	}
	if err := f.isStillThere(ctx); err != nil { // or it has become longer
		return false, err
	}
	return learns(false)
}

// isSingle reports whether nothing can be asked while the server sends content.
func (f *foundFile) isSingle() bool { return f.ftp != nil || f.b.IsSingle() }

// readPart keeps errors that come with the last bytes. io.ReadFull would turn a clean EOF one byte short into the same error
// that a broken HTTP response can return at exactly that point.
func readPart(in io.Reader, p []byte) (n int, err error) {
	for n < len(p) && err == nil {
		var more int
		more, err = in.Read(p[n:])
		n += more
	}
	if err == io.EOF {
		err = nil
	}
	return n, err
}

func checkEnd(in io.Reader, err error) error {
	if err == nil {
		var extra [1]byte
		var n int
		n, err = io.ReadFull(in, extra[:])
		if n > 0 {
			return errTooLong
		}
	}
	if err == io.EOF {
		return nil
	}
	return err
}

func (f *foundFile) part(ctx context.Context, from, to int64) (part []byte, err error) {
	size := *f.now.Size
	if from == size && from > 0 {
		return nil, nil // there is nothing to ask for, and some servers call that a mistake
	}
	isWhole := from == 0 && to == size
	in, err := f.open(ctx, from, to)
	switch {
	case f.ignoresRanges(err):
		return f.fromStart(ctx, from, to)
	case err != nil:
		return nil, err
	}
	// Only a part that ends exactly at its end is certainly the right one: a server that ignores the range sends the whole file.
	part = make([]byte, to-from+1)
	n, err := readPart(alive{ctx, in}, part)
	switch {
	case err != nil || int64(n) < to-from:
		_ = in.Close()
		if int64(n) < to-from {
			return nil, endedEarly(to-from-int64(n), err)
		}
		return nil, err
	case n == len(part) && isWhole:
		_ = in.Close()
		return nil, errTooLong
	case n == len(part) && from == 0:
		f.in = joined{io.MultiReader(bytes.NewReader(part[n-1:]), in), in}
	case n == len(part):
		_ = in.Close()
		return f.fromStart(ctx, from, to)
	default:
		closeErr := in.Close()
		if f.ftp != nil && closeErr != nil {
			return nil, closeErr
		}
	}
	return part[:to-from], f.isStillThere(ctx)
}

// ignoresRanges reports whether the server can have sent the whole file in place of a part, if opening it has failed. rclone knows
// that only for some backends. What a lens on a web page gets from the start of a file makes no sense to it in the middle.
func (f *foundFile) ignoresRanges(err error) bool {
	if err == nil || errors.Is(err, fs.ErrorRangeIgnored) {
		return err != nil
	}
	_, isDirect := f.b.Fs.(*http.Fs)
	return !isDirect && f.b.CodeOf(err) == wire.CodeRemoteError && f.b.Any(func(f fs.Fs) bool { _, ok := f.(*http.Fs); return ok })
}

// joined is a reader with the end of another one.
type joined struct {
	io.Reader
	io.Closer
}

// fromStart is part for a server that can only send the whole file.
func (f *foundFile) fromStart(ctx context.Context, from, to int64) ([]byte, error) {
	if from > mostDropped {
		return nil, errNoMiddle
	}
	in, err := f.whole(ctx)
	if err != nil {
		return nil, err
	}
	f.in = in
	if n, err := io.CopyN(io.Discard, alive{ctx, in}, from); err != nil {
		return nil, endedEarly(from-n, err)
	}
	part := make([]byte, to-from)
	if n, err := readPart(alive{ctx, in}, part); int64(n) < to-from {
		return nil, endedEarly(to-from-int64(n), err)
	} else if err != nil {
		return nil, err
	}
	if to == *f.now.Size {
		if err := checkEnd(in, nil); err != nil {
			return nil, err
		}
	}
	if f.isSingle() {
		if to < *f.now.Size {
			return part, nil // rest looks at the end
		}
		if err := f.stop(); err != nil {
			return nil, err
		}
	}
	return part, f.isStillThere(ctx)
}

func (f *foundFile) rest(ctx context.Context, from int64, to *inTurn) error {
	isSingle := f.isSingle()
	if f.in == nil {
		// The first part can be from a moment ago. After the server has begun to send, a new file cannot get into these bytes. If
		// nobody can ask it then, that has to wait until the end.
		if isSingle {
			if err := f.isStillThere(ctx); err != nil {
				return err
			}
		}
		in, err := f.open(ctx, from, *f.now.Size)
		if f.ignoresRanges(err) {
			_, err = f.fromStart(ctx, from, from)
		} else if err == nil {
			if f.in = in; !isSingle {
				err = f.isStillThere(ctx)
			}
		}
		if err != nil {
			return err
		}
	}
	f.isRunning.Store(true)
	block := make([]byte, blockSize)
	for to.left > 0 {
		n, err := alive{ctx, f.in}.Read(block)
		if int64(n) >= to.left {
			// The last bytes have to wait until it is certain that they are the last ones, and that nobody has written into the file
			// since the server has begun to send.
			if int64(n) > to.left {
				return errTooLong
			}
			if err = checkEnd(f.in, err); err != nil {
				return err
			}
			if isSingle {
				err = f.stop()
			}
			if err = errors.Join(err, f.isStillThere(ctx)); err != nil {
				return err
			}
		}
		if _, writeErr := to.Write(block[:n]); writeErr != nil {
			return writeErr
		}
		if err != nil {
			return endedEarly(to.left, err)
		}
	}
	return nil
}

// isStillThere returns nil if the file has not changed since it was found. Between that and the request for its content, another
// one can have got its name.
func (f *foundFile) isStillThere(ctx context.Context) error {
	if f.ftp != nil {
		now, err := f.ftp.Describe()
		if err == nil && !isSame(f.b.Fs, now, f.now) || errors.Is(err, errors.ErrUnsupported) { // it is a folder by now
			err = errIsAnother
		}
		return err
	}
	switch f.b.Fs.(type) {
	case *http.Fs:
		if f.isRunning.Load() {
			break // somebody can have written into it since that answer
		}
		// The answer with the content has described the file too.
		if now := f.b.EntryOf(ctx, f.o, f.path); !isSame(f.b.Fs, now, f.now) {
			return errIsAnother
		}
		return nil
	case *s3.Fs:
		now := f.b.EntryOf(ctx, f.o, f.path)
		now.MTime = now.Listed
		return f.has(ctx, f.o, now)
	}
	var o fs.Object
	var now wire.Entry
	err := f.b.AskAgain(ctx, func() (err error) {
		if o, now, err = f.b.Find(ctx, f.path); err != nil {
			return err
		}
		rcl.Progress(ctx)
		now, err = describe(ctx, f.b, f.path, o, now)
		return err
	})
	if err != nil {
		return err
	}
	return f.has(ctx, o, now)
}

// has returns nil if o is the file that was found, with now as its entry.
func (f *foundFile) has(ctx context.Context, o fs.Object, now wire.Entry) error {
	text, _, hasHash := stamp(ctx, f.b, o)
	// A hasher learns the hash while somebody reads. The time is not in the text if nobody can set it there.
	if hasHash == f.hasHash && text != f.stamp || !isSame(f.b.Fs, now, f.now) {
		return errIsAnother
	}
	return nil
}

// Room implements volume.Files.
func (t *Files) Room(at wire.Location) volume.Room {
	room := t.room(at, 0)
	if room.IsLimited {
		// Each connection to a server belongs to the lens through which it was opened.
		left := t.runtime.Left(at.Connection)
		room.Together, room.Most = max(0, room.Together-left), max(0, room.Most-left)
	}
	return room
}

func (t *Files) room(at wire.Location, depth int) volume.Room {
	const mostStreams, mostLists, mostNested = 8, 4, 100
	room := volume.Room{Connection: at.Connection, Streams: mostStreams, Lists: mostLists}
	c, places, err := t.runtime.BuiltOn(at, depth > 0)
	limit := ""
	switch {
	case err != nil || depth > mostNested:
		return room // no call will work
	case len(places) == 1:
		return t.room(places[0], depth+1)
	case len(places) > 1: // nobody can say which of them has a file
		for _, place := range places {
			one := t.room(place, depth+1)
			room.Streams, room.Lists = min(room.Streams, one.Streams), min(room.Lists, one.Lists)
			if one.IsLimited && (!room.IsLimited || one.Together < room.Together) {
				room.IsLimited, room.Together, room.Most = true, one.Together, one.Most
			}
		}
		return room
	case c.Type == "ftp":
		room.Streams, room.Lists = 4, 2
		limit = c.Options["concurrency"]
	case c.Type == "sftp":
		limit = c.Options["connections"]
	}
	if most, err := strconv.Atoi(limit); err == nil && most > 0 {
		room.Streams = max(1, min(room.Streams, most-1))
		room.Lists = max(1, min(room.Lists, most-room.Streams))
		room.IsLimited, room.Together, room.Most = true, max(1, most-1), most
	}
	return room
}
