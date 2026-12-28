package rcl

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"syscall"
	"time"
	"unsafe"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	rclone "github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/lib/file"
)

// This file writes the new files of uploads on the local disk and on SFTP servers. Whoever may write into the folder sees the name
// of such a file as soon as it is there, and can give it to something else, such as a link to a file of the user. rclone opens a
// file by its name to write into it, and sets its time by its name. Here, the content goes through the file that is open since it was
// made, and whatever is opened by the name after that has to be the same file before it gets the time.

// NewFile is what PutNew writes.
type NewFile struct {
	Name    string
	Content io.Reader
	Size    int64 // or -1
	Time    time.Time
	// Replaces is the file that the new one will replace, or "". Then nobody can read the new content meanwhile who could not read
	// that one.
	Replaces string
}

// PutNew makes a file and writes it. made describes the file, so that IsStill, SetMode and TakeRights know it again, or is nil if the
// server does not show it. mode is what SetMode needs to give the file the permissions that every new file gets there, or 0 if it has
// them already. If something has the name, that stays, the error is os.ErrExist, and nobody has read the content. If the file would be
// open to more people than the one that it replaces, the error is ErrTooOpen, and if something else has got its name meanwhile,
// ErrOther. After a lost connection, a part of the file can be there. For backends other than the local disk and SFTP, the error is
// errors.ErrUnsupported.
func (b *Backend) PutNew(ctx context.Context, n NewFile) (made os.FileInfo, mode fs.FileMode, err error) {
	var first, now fs.FileMode // of every new file there, and of this one
	switch f := b.Fs.(type) {
	case *local.Fs:
		made, first, now, err = b.putOnDisk(ctx, f, n)
	case *sftp.Fs:
		made, first, now, err = putOnSFTP(ctx, f, n)
	default:
		err = errors.ErrUnsupported
	}
	if err != nil {
		return nil, 0, err
	}
	if first == now {
		first = 0
	}
	return made, first, nil
}

// IsStill reports whether a file that the target has just shown is the one that made describes, or true if made is nil. For a disk that
// numbers its files anew, it can be false for the same file, so whoever asks has to find another proof then.
func (b *Backend) IsStill(ctx context.Context, o rclone.Object, made os.FileInfo) bool {
	if f, ok := b.Fs.(*local.Fs); ok {
		file, info, err := openToRead(ctx, pathOnDisk(f, o.Remote()), false)
		if err != nil {
			return false
		}
		_ = file.Close()
		return isStill(made, info)
	}
	return made == nil || o.Size() == made.Size() && isAt(o.ModTime(ctx), made.ModTime())
}

// isStill reports whether now describes the file that made does, or any file if made is nil. Nobody can ask an SFTP server for more
// than the size and the time.
func isStill(made, now os.FileInfo) bool {
	return now.Mode().IsRegular() && (made == nil || isAlike(made, now) && isSameOnDisk(made, now))
}

func isAlike(a, b os.FileInfo) bool { return a.Size() == b.Size() && isAt(a.ModTime(), b.ModTime()) }

// IsSame reports whether two answers of OpenedBack are about one file. With isOpen, it was open all the time between them.
func IsSame(first, now os.FileInfo, isOpen bool) bool {
	switch {
	case first == nil || now == nil:
		return first == nil && now == nil
	case isOpen: // some disks show another number for it each time
		return isAlike(first, now)
	}
	return isStill(first, now)
}

// fileOnDisk describes a file on the local disk together with the handle that Linux has for it, or "". A new file can get the number
// of one that was deleted a moment ago, but not its handle.
type fileOnDisk struct {
	os.FileInfo
	handle string
}

func statOnDisk(f *os.File) (os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return fileOnDisk{info, handleOf(f)}, nil
}

var sameFile = os.SameFile // tests have disks of their own

// isSameOnDisk is true for files on SFTP servers. FUSE, FAT and some disks in a network number a file anew when the system has
// forgotten it, so if it is false, that alone must not end anything for good.
func isSameOnDisk(a, b os.FileInfo) bool {
	one, isOnDisk := a.(fileOnDisk)
	other, _ := b.(fileOnDisk)
	return !isOnDisk || sameFile(one.FileInfo, other.FileInfo) && (one.handle == "" || other.handle == "" || one.handle == other.handle)
}

// isAt reports whether two times are the same one for SFTP, which has whole seconds, in 32 bits.
func isAt(a, b time.Time) bool { return uint32(a.Unix()) == uint32(b.Unix()) }

// OpenBack opens a file at the target to read it back. If somebody has put a pipe there on the local disk, or a link and the connection
// does not follow links, that is an error; rclone would wait until somebody writes into the pipe.
func OpenBack(ctx context.Context, o rclone.Object, options ...rclone.OpenOption) (io.ReadCloser, error) {
	f, isOnDisk := o.Fs().(*local.Fs)
	from, isRest := restOf(options)
	if !isOnDisk || !isRest {
		return o.Open(ctx, options...)
	}
	file, _, err := openToRead(ctx, pathOnDisk(f, o.Remote()), isOn(f, "FollowSymlinks"))
	if err != nil {
		return nil, err
	}
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

// restOf returns where a reading begins that goes to the end of the file, as it does after a read error. It is false for any other part.
func restOf(options []rclone.OpenOption) (from int64, ok bool) {
	for _, option := range options {
		part, isPart := option.(*rclone.RangeOption)
		if !isPart || part.Start < 0 || part.End >= 0 {
			return 0, false
		}
		from = part.Start
	}
	return from, true
}

// leaseFor is a little longer than Linux waits until it takes a lease away.
const leaseFor = 50 * time.Second

// openNow opens something on the local disk with a mode that has O_NONBLOCK, so that nobody waits for a pipe. Another program can have a
// lease on a file, as Samba does. The system asks for it then, and until it has it, the file cannot be opened like this.
func openNow(ctx context.Context, name string, mode int) (*os.File, error) {
	for begin := time.Now(); ; {
		f, err := os.OpenFile(name, mode, 0)
		if !errors.Is(err, syscall.EAGAIN) || time.Since(begin) > leaseFor {
			return f, err
		}
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}
}

// OpenedBack describes the file that OpenBack has opened. It is nil for backends other than the local disk and SFTP.
func (b *Backend) OpenedBack(ctx context.Context, name string, in io.Reader) (os.FileInfo, error) {
	switch f := b.Fs.(type) {
	case *local.Fs:
		if file, ok := in.(*os.File); ok {
			return statOnDisk(file)
		}
	case *sftp.Fs:
		if file := reflect.Indirect(reflect.ValueOf(in)).FieldByName("sftpFile"); file.IsValid() {
			// Stat of the library would wait until all is read.
			opened := file.Elem()
			stat, err := describeOpened((*pkgsftp.Client)(opened.FieldByName("c").UnsafePointer()), opened.FieldByName("handle").String())
			if err == nil {
				if info := infoOnSFTP(stat, name); saysTime(info) {
					return info, nil
				}
			} else if !IsAnswerOfSFTP(err) {
				return nil, err
			}
			return lstatOnSFTP(ctx, f, name) // see stat
		}
	}
	return nil, nil
}

// mayHave reports whether a new file with these permissions is open to nobody who cannot use the old one.
func (r *Rights) mayHave(now Rights) bool {
	return now.mode&^r.forNew(now.gid == r.gid && string(now.list) == string(r.list))&forOthers == 0
}

func (b *Backend) putOnDisk(ctx context.Context, f *local.Fs, n NewFile) (made os.FileInfo, first, now fs.FileMode, err error) {
	name := pathOnDisk(f, n.Name)
	out, first, err := makeOnDisk(name, n.Replaces != "")
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(name)
		}
	}()
	if made, err = statOnDisk(out); err != nil {
		return nil, 0, 0, err
	}
	now = made.Mode().Perm()
	if n.Replaces != "" && now&forOthers != 0 { // such as on a disk without permissions
		was, err := b.rightsOf(ctx, n.Replaces)
		if err != nil {
			return nil, 0, 0, err
		}
		has, err := rightsOfOpened(out)
		if err != nil {
			return nil, 0, 0, err
		}
		if was != nil && has != nil && !was.mayHave(*has) {
			return nil, 0, 0, ErrTooOpen
		}
	}
	if !isOn(f, "NoPreAllocate") {
		if err := file.PreAllocate(n.Size, out); errors.Is(err, file.ErrDiskFull) {
			return nil, 0, 0, err
		}
	}
	in := &sized{Reader: n.Content, size: n.Size}
	if _, err := io.CopyBuffer(struct{ io.Writer }{out}, in, make([]byte, 256<<10)); err != nil {
		return nil, 0, 0, err
	}
	if err := out.Close(); err != nil {
		return nil, 0, 0, err
	}
	// Some systems set the time once more when a file on another computer is closed, so this comes last.
	last, info, err := openToRead(ctx, name, false)
	if err != nil {
		return nil, 0, 0, err
	}
	if !isSameOnDisk(made, info) { // then its content has to prove that it is the same one
		err = in.isEndOf(last, info.Size(), n.Name)
	}
	if err == nil && !isOn(f, "NoSetModTime") {
		err = setTimeOnDisk(last, n.Time)
	}
	if err == nil {
		made, err = statOnDisk(last)
	}
	return made, first, now, errors.Join(err, last.Close())
}

func putOnSFTP(ctx context.Context, f *sftp.Fs, n NewFile) (made os.FileInfo, first, now fs.FileMode, err error) {
	defer keepOpen(f)()
	// Others would slow the upload down if they used the same connection. Until it is given back, nothing here may ask rclone for
	// one, because the user can allow only one.
	c, err := getConnectionToSFTP(f, ctx)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { putConnectionToSFTP(f, &c, err) }()
	client := clientOf(f, c)
	name, replaces := pathOnSFTP(f, n.Name), ""
	if n.Replaces != "" {
		replaces = pathOnSFTP(f, n.Replaces)
	}
	o, first, now, err := makeForUpload(client, name, replaces, n.Size)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() {
		o.close()
		if err != nil {
			_ = RemoveOnSFTP(client, name)
		}
	}()
	Progress(ctx)

	// rclone does the same. With the size, the library sends many parts at once.
	in := &sized{Reader: n.Content, size: n.Size}
	size, err := o.file.ReadFrom(in)
	if err != nil {
		return nil, 0, 0, err
	}
	then, setsTime := n.Time, isOn(f, "SetModTime")
	if setsTime {
		err = setTimeOfOpened(client, o.file, then)
	} else if made, err = o.stat(); err == nil {
		then = made.ModTime()
	}
	if err != nil && !IsAnswerOfSFTP(err) {
		return nil, 0, 0, err
	}
	if err := o.file.Close(); err != nil {
		return nil, 0, 0, err
	}
	o.file = nil
	o.info, err = client.Lstat(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, 0, 0, rclone.ErrorObjectNotFound // nobody could know the file again if it came back
	case err != nil:
		return nil, 0, 0, err
	case !o.info.Mode().IsRegular():
		return nil, 0, 0, errOther(n.Name)
	case o.info.Size() != size: // such as with a full disk, of which some servers say nothing
		return nil, 0, 0, fmt.Errorf("the copy is not the same as the source: it has %d bytes instead of %d", o.info.Size(), size)
	case isAt(o.info.ModTime(), then):
		return o.info, first, now, nil
	}
	// Some servers set the time once more when a file is complete, or do not set that of an open file. But this can also be another file
	// by now, so the end of its content has to prove that it is the same one.
	if err = o.open(); err == nil {
		err = in.isEndOf(o.file, size, name)
	}
	if err == nil && setsTime {
		err = o.setTime(n.Time)
	}
	if err == nil {
		made, err = o.stat()
	}
	return made, first, now, err
}

// makeForUpload makes an empty file and leaves it open. With replaces, it is closed for whoever cannot use that file. first is the
// mode that every new file gets there, and now the one that this file has.
//
// The library cannot send the mode together with the request for the file. So a new file is open at first for whoever the
// server opens it for, and somebody who opens it in that moment would see what is written into it later.
func makeForUpload(client *pkgsftp.Client, name, replaces string, size int64) (o *openedOnSFTP, first, now fs.FileMode, err error) {
	o, open, err := makeOnSFTP(client, name, os.O_EXCL)
	if replaces == "" && IsAnswerOfSFTP(err) && !errors.Is(err, os.ErrExist) && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		// Nothing has the name, so perhaps the server does not know that word. Without it, nothing is emptied that somebody puts there
		// in this moment.
		o, open, err = makeOnSFTP(client, name, 0)
	}
	if err != nil || replaces == "" || open.mode&forOthers == 0 {
		return o, open.mode, open.mode, err
	}
	defer func() {
		if err != nil && o != nil {
			o.close()
		}
	}()
	was := Rights{}
	switch info, err := client.Lstat(replaces); {
	case errors.Is(err, os.ErrNotExist): // it has gone meanwhile
	case err != nil:
		return o, 0, 0, err
	case !info.Mode().IsRegular():
		return o, 0, 0, fmt.Errorf("%q is not a file any more", replaces)
	case !saysMode(info):
		return o, open.mode, open.mode, nil // nobody knows for whom it is open
	default:
		was = rightsOnSFTP(info)
	}
	if was.mayHave(open) {
		// Some servers refuse this, and others say yes and do nothing. It is not needed.
		if err := o.file.Chmod(private); err != nil && !IsAnswerOfSFTP(err) {
			return o, 0, 0, err
		}
		has, err := o.rights()
		return o, open.mode, has.mode, err
	}
	// Some servers give a file its permissions only when it is complete, and others do not even show it before. What has the name then can
	// be the file of somebody else, so the one that gets the content is asked itself.
	isHidden := o.born == nil
	o.close()
	info, err := client.Lstat(name)
	if err != nil {
		return o, 0, 0, err
	}
	complete := rightsOnSFTP(info)
	err = RemoveOnSFTP(client, name)
	if err != nil && !IsAnswerOfSFTP(err) {
		return o, 0, 0, err
	}
	isTaken := err != nil
	mayHaveIt := !isTaken && info.Mode().IsRegular() && was.mayHave(complete)
	switch {
	case isHidden && !mayHaveIt: // it would have these permissions before anybody can change them
		return o, 0, 0, ErrTooOpen
	case isHidden: // so nobody can read what is written into it
		o, open, err = makeOnSFTP(client, name, os.O_EXCL)
		if err == nil && o.born != nil && !was.mayHave(open) { // the first one was only gone for a moment
			err = ErrTooOpen
		}
		return o, complete.mode, complete.mode, err
	case mayHaveIt && size == 0: // there is nothing to read
		o, _, err = makeOnSFTP(client, name, os.O_EXCL)
		return o, complete.mode, complete.mode, err
	case mayHaveIt:
		o, err = makeComplete(client, name, size)
		switch {
		case err == nil:
			has, err := o.rights()
			if err == nil && has.uid != rightsOnSFTP(o.born).uid { // whoever could read the first bytes can have copied them
				err = errOther(name)
			}
			if err != nil || was.mayHave(has) {
				return o, has.mode, has.mode, err
			}
			o.close()
		case !IsAnswerOfSFTP(err) || errors.Is(err, os.ErrExist):
			return o, 0, 0, err
		}
		// The server opens a file only once, for example because nobody may write into a complete one, or the look was wrong.
		if err = RemoveOnSFTP(client, name); err != nil && !IsAnswerOfSFTP(err) {
			return o, 0, 0, err
		}
		isTaken = err != nil && !errors.Is(err, os.ErrNotExist)
	}
	o, first, err = makeApart(client, name, isTaken)
	if err != nil {
		return o, 0, 0, err
	}
	has, err := o.rights()
	if err == nil && !was.mayHave(has) {
		err = ErrTooOpen
	}
	if info.Mode().IsRegular() {
		// What an open file shows can be more than a new file gets there. But somebody else can have put this one there, so it must not
		// add anything.
		first &= 0o700 | complete.forNew(has.gid == complete.gid)
	}
	return o, first, has.mode, err
}

// makeOnSFTP makes an empty file and leaves it open, also for others. With os.O_EXCL, the server refuses that if something has the
// name.
func makeOnSFTP(client *pkgsftp.Client, path string, exclusive int) (o *openedOnSFTP, open Rights, err error) {
	file, err := client.OpenFile(path, os.O_WRONLY|os.O_CREATE|exclusive)
	if err != nil {
		if IsAnswerOfSFTP(err) { // the servers have no word for a name that is taken
			if _, lookErr := client.Lstat(path); lookErr == nil {
				err = fmt.Errorf("%w: %w", os.ErrExist, err)
			}
		}
		return nil, open, err
	}
	o = &openedOnSFTP{client: client, path: path, file: file, done: func() {}}
	info, err := o.stat()
	switch {
	case errors.Is(err, os.ErrNotExist): // the server shows a file only when it is complete
		return o, Rights{mode: forOthers}, nil
	case err == nil && (!info.Mode().IsRegular() || info.Size() != 0): // it has opened something that was there
		err = errOther(path)
	}
	if err != nil {
		o.close()
		return nil, open, err
	}
	o.info, o.born = info, info
	return o, rightsOnSFTP(info), nil
}

// makeComplete makes a file on a server that gives it its permissions when it is complete, and opens it once more. What is in the
// file then proves that it is still the same one, and nothing is written before that. The content goes over it.
func makeComplete(client *pkgsftp.Client, name string, size int64) (o *openedOnSFTP, err error) {
	o, _, err = makeOnSFTP(client, name, os.O_EXCL)
	if err != nil {
		return nil, err
	}
	proof := []byte(rand.Text())
	if size > 0 {
		proof = proof[:min(size, int64(len(proof)))]
	}
	_, err = o.file.Write(proof)
	if err = errors.Join(err, o.file.Close()); err != nil {
		return nil, err
	}
	if o.file, err = client.OpenFile(name, os.O_RDWR); err != nil { // makes nothing, and empties nothing
		return nil, err
	}
	found := make([]byte, len(proof))
	if _, err = o.file.ReadAt(found, 0); err == nil && string(found) != string(proof) || errors.Is(err, io.EOF) {
		err = errOther(name)
	}
	if err == nil && size < 0 { // the content can be shorter than that
		if err = o.file.Truncate(0); IsAnswerOfSFTP(err) {
			err = nil // if something of the proof is left, the size will show it
		}
	}
	if err != nil {
		o.close()
		return nil, err
	}
	return o, nil
}

// sized tells the library how much there is to read, and keeps the end of that.
type sized struct {
	io.Reader
	size, read int64
	end        [32 << 10]byte
}

func (s *sized) Size() int64 { return s.size }

func (s *sized) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	last := p[max(0, n-len(s.end)):n]
	copy(s.end[:], s.end[len(last):])
	copy(s.end[len(s.end)-len(last):], last)
	s.read += int64(n)
	return n, err
}

// isEndOf returns an error if an open file has another size or another end than what was read here.
func (s *sized) isEndOf(file io.ReaderAt, size int64, name string) error {
	if size != s.read {
		return errOther(name)
	}
	end := s.end[len(s.end)-int(min(size, int64(len(s.end)))):]
	found := make([]byte, len(end))
	_, err := file.ReadAt(found, size-int64(len(end)))
	if err == nil && !bytes.Equal(found, end) || errors.Is(err, io.EOF) {
		err = errOther(name)
	}
	return err
}

// GoOn writes a small file to its end that an earlier try has begun, and gives it its time, on the local disk and on SFTP servers. Its
// name can lead to something else by now, so nothing is emptied, and what is in the open file has to be the beginning of the content.
func (b *Backend) GoOn(ctx context.Context, name, content string, t time.Time) error {
	switch f := b.Fs.(type) {
	case *local.Fs:
		path := pathOnDisk(f, name)
		file, _, err := openRegular(ctx, path, os.O_RDWR, false)
		if err == nil {
			err = errors.Join(writeRest(file, name, content), file.Close())
		}
		if err != nil {
			return err
		}
		last, _, err := openToRead(ctx, path, false) // see putOnDisk
		if err != nil {
			return err
		}
		if err = writeRest(last, name, content); err == nil { // nothing is left
			err = setTimeOnDisk(last, t)
		}
		return errors.Join(err, last.Close())
	case *sftp.Fs:
		defer keepOpen(f)()
		client, info, err := askSFTP(ctx, f, name)
		if err == nil && !info.Mode().IsRegular() {
			err = errOther(name)
		}
		if err != nil {
			return err
		}
		o := &openedOnSFTP{client: client, path: pathOnSFTP(f, name), done: func() {}}
		file, err := client.OpenFile(o.path, os.O_RDWR) // makes nothing, and empties nothing
		if err == nil {
			err = errors.Join(writeRest(file, name, content), file.Close())
		}
		if err != nil {
			return err
		}
		defer o.close()
		if err = o.open(); err == nil {
			err = writeRest(o.file, name, content)
		}
		if err == nil {
			o.info, err = o.stat()
		}
		if err == nil {
			err = o.setTime(t)
		}
		return err
	}
	return errors.ErrUnsupported
}

// writeRest writes what is missing in an open file at the end of its content. If anything else is in it, it stays as it is.
func writeRest(file interface {
	io.ReaderAt
	io.WriterAt
}, name, content string) error {
	found := make([]byte, len(content)+1)
	n, err := file.ReadAt(found, 0)
	switch {
	case err != nil && !errors.Is(err, io.EOF):
		return err
	case !strings.HasPrefix(content, string(found[:n])):
		return errOther(name)
	case n == len(content):
		return nil
	}
	_, err = file.WriteAt([]byte(content[n:]), int64(n))
	return err
}

// setTime sets the time of the open file. Some servers refuse that or do nothing, and change only what has a name.
func (o *openedOnSFTP) setTime(t time.Time) error {
	err := setTimeOfOpened(o.client, o.file, t)
	if err == nil {
		o.info, err = o.stat() // which can have another time than before
		if err != nil || isAt(o.info.ModTime(), t) {
			return err
		}
	} else if !IsAnswerOfSFTP(err) || o.born != nil && rightsOnSFTP(o.info).uid != rightsOnSFTP(o.born).uid {
		return err // see change for the file of somebody else
	}
	return o.byName(func() error {
		if err := o.client.Chtimes(o.path, t, t); err != nil {
			return fmt.Errorf("cannot set the time of the new file; if the server allows that to nobody, turn off set_modtime for the connection: %w", err)
		}
		return nil
	})
}

// setTimeOfOpened is Chtimes of the library for an open file, which it does not have.
func setTimeOfOpened(client *pkgsftp.Client, file *pkgsftp.File, t time.Time) error {
	const accessAndChange = 8 // SSH_FILEXFER_ATTR_ACMODTIME
	seconds := uint32(t.Unix())
	return changeOpened(client, reflect.ValueOf(file).Elem().FieldByName("handle").String(), accessAndChange, struct{ Access, Change uint32 }{seconds, seconds})
}

//go:linkname changeOpened github.com/pkg/sftp.(*Client).fsetstat
func changeOpened(c *pkgsftp.Client, handle string, what uint32, values any) error

//go:linkname describeOpened github.com/pkg/sftp.(*Client).fstat
func describeOpened(c *pkgsftp.Client, handle string) (*pkgsftp.FileStat, error)

//go:linkname infoOnSFTP github.com/pkg/sftp.fileInfoFromStat
func infoOnSFTP(stat *pkgsftp.FileStat, name string) os.FileInfo

// connectionToSFTP is a connection in the pool of rclone, which hides its type.
type connectionToSFTP struct{}

//go:linkname getConnectionToSFTP github.com/rclone/rclone/backend/sftp.(*Fs).getSftpConnection
func getConnectionToSFTP(f *sftp.Fs, ctx context.Context) (*connectionToSFTP, error)

//go:linkname putConnectionToSFTP github.com/rclone/rclone/backend/sftp.(*Fs).putSftpConnection
func putConnectionToSFTP(f *sftp.Fs, c **connectionToSFTP, err error)

func clientOf(f *sftp.Fs, c *connectionToSFTP) *pkgsftp.Client {
	hidden := reflect.TypeOf(f).Elem()
	pool, _ := hidden.FieldByName("pool")
	return clientIn(reflect.NewAt(pool.Type.Elem().Elem(), unsafe.Pointer(c)))
}
