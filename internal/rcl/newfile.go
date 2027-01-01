package rcl

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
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
	// Planned means the temporary name is part of a saved plan. Always create it exclusively
	// and leave it after an error. Another writer can reuse the name before cleanup.
	Planned bool
	// Replaces is the file that the new one will replace, or "". Then nobody can read the new content meanwhile who could not read
	// that one.
	Replaces string
	// Shuts are bits for others that the file must not have, not even while it arrives, because a program does not want them to read it. A
	// server or a disk that keeps no permissions gets the file all the same.
	Shuts fs.FileMode
	// From is an unfinished file that Content is the rest of, or nil. If it is no good, the error is ErrNoHalf or that of its Check, and nothing was
	// written.
	From *Begun
	// Flushed is called now and then with how much of the file is on the disk of the target for certain, and with what Begun.Mode has to be. If it was
	// called, or with From or Planned, the file stays after an error.
	Flushed func(size int64, mode fs.FileMode)
}

// PutNew makes a file and writes it. made describes the file, so that IsStill, SetMode and TakeRights know it again, or is nil if the
// server does not show it. mode is what SetMode needs to give the file the permissions that every new file gets there, or 0 if it has
// them already. If something has the name, that stays, the error is os.ErrExist, and nobody has read the content. If the file would be
// open to more people than it may be, the error is ErrTooOpen, and if something else has got its name meanwhile,
// ErrOther. After a lost connection, a part of the file can be there. For backends other than the local disk, SFTP and SMB, the error is
// errors.ErrUnsupported. Over SMB the caller sets the time.
func (b *Backend) PutNew(ctx context.Context, n NewFile) (made os.FileInfo, mode fs.FileMode, err error) {
	var first, now fs.FileMode // of every new file there, and of this one
	switch f := b.Fs.(type) {
	case *local.Fs:
		made, first, now, err = b.putOnDisk(ctx, f, n)
	case *sftp.Fs:
		made, first, now, err = putOnSFTP(ctx, f, n)
	case *smb.Fs:
		made, err = putOnSMB(ctx, f, n)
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
		return Paced(o).Open(ctx, options...)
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
	if from, isPaced := in.(*paced); isPaced {
		in = from.ReadCloser
	}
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

// allowed says who may read a new file at most.
type allowed struct {
	was   *Rights     // the permissions of the file that it replaces, or nil if there is none, or if the server does not say them
	shuts fs.FileMode // see NewFile
}

func allowedOnSFTP(client *pkgsftp.Client, replaces string, shuts fs.FileMode) (a allowed, err error) {
	if a.shuts = shuts; replaces != "" {
		a.was, err = replacedOnSFTP(client, replaces)
	}
	return a, err
}

func (a allowed) mayHave(now Rights) bool { return now.mode&a.shuts == 0 && a.isAsOld(now) }

// isAsOld is mayHave without what only a program wants.
func (a allowed) isAsOld(now Rights) bool { return a.was == nil || a.was.mayHave(now) }

// forUpload returns the mode with which a new file can arrive, in the group that new files get.
func (a allowed) forUpload(gid int) fs.FileMode {
	mode := fs.FileMode(0o644)
	if a.was != nil {
		mode = a.was.forUpload(gid)
	}
	return mode &^ a.shuts
}

func (b *Backend) putOnDisk(ctx context.Context, f *local.Fs, n NewFile) (made os.FileInfo, first, now fs.FileMode, err error) {
	name := pathOnDisk(f, n.Name)
	var out *os.File
	if n.From != nil {
		out, first, err = goOnOnDisk(ctx, f, n)
	} else {
		out, first, err = makeOnDisk(name, n.Replaces != "", n.Shuts != 0)
	}
	if err != nil {
		return nil, 0, 0, err
	}
	written, last, every := int64(0), int64(0), first
	mine, err := statOnDisk(out)
	defer func() {
		if err == nil {
			return
		}
		if n.Flushed != nil && written > 0 && Sync(out) == nil { // so a pause loses nothing
			last = n.Size - n.rest() + written
			n.Flushed(last, every)
		}
		_ = out.Close()
		if last > 0 || n.From != nil || n.Planned {
			return
		}
		// Somebody else can have given the name to something else by now.
		if info, lookErr := os.Lstat(name); lookErr == nil && (mine == nil || isSameOnDisk(mine, fileOnDisk{FileInfo: info})) {
			_ = os.Remove(name)
		}
	}()
	if made = mine; err != nil {
		return nil, 0, 0, err
	}
	if n.Replaces != "" && n.From == nil {
		took, err := takeAccess(out, pathOnDisk(f, n.Replaces))
		// It can be another file then, also after an error, and only a file that is known here is deleted.
		info, statErr := statOnDisk(took)
		if out = took; statErr == nil {
			mine, made = info, info
		}
		if err = cmp.Or(err, statErr); err != nil {
			return nil, 0, 0, err
		}
	}
	if n.Replaces != "" && n.From != nil {
		if isWider, err := isWiderThan(name, pathOnDisk(f, n.Replaces)); err != nil {
			return nil, 0, 0, err
		} else if isWider {
			return nil, 0, 0, ErrTooOpen
		}
	}
	now = made.Mode().Perm()
	if n.Replaces != "" && now&forOthers != 0 { // such as on a disk without permissions, where Shuts means nothing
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
	if !isOn(f, "NoPreAllocate") && n.From == nil {
		if err := file.PreAllocate(n.Size, out); errors.Is(err, file.ErrDiskFull) {
			return nil, 0, 0, err
		}
	}
	in, buffer, isNamed := &sized{Reader: n.Content, size: n.rest()}, make([]byte, 256<<10), false
	last, err = n.writeFlushed(ctx, in, first, func(in io.Reader) error {
		n, err := io.CopyBuffer(struct{ io.Writer }{out}, in, buffer)
		written += n
		return err
	}, func() error {
		err := Sync(out)
		if err == nil && !isNamed { // its name has to be there too
			isNamed, err = true, b.Flush(folderOnDisk(n.Name))
		}
		return err
	})
	if err != nil {
		return nil, 0, 0, err
	}
	setsTime := !isOn(f, "NoSetModTime")
	var at *time.Time
	if setsTime {
		at = &n.Time
	}
	if err := errors.Join(finishNew(out, at), out.Close()); err != nil {
		return nil, 0, 0, err
	}
	// Some systems set the time once more when a file on another computer is closed, so this comes last.
	again, info, err := openToRead(ctx, name, false)
	if err != nil {
		return nil, 0, 0, err
	}
	if !isSameOnDisk(made, info) { // then its content has to prove that it is the same one
		err = in.isEndOf(again, info.Size()-n.Size+n.rest(), info.Size(), n.Name)
	}
	if err == nil && setsTime && !hasTime(info, n.Time) {
		err = setTimeOnDisk(again, n.Time)
	}
	if err == nil {
		made, err = statOnDisk(again)
	}
	return made, first, now, errors.Join(err, again.Close())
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
	var o *openedOnSFTP
	var every *Rights
	if n.From != nil {
		o, err = goOnOnSFTP(ctx, client, name, n)
	} else {
		o, every, err = makeForUpload(client, name, replaces, n.Shuts, n.Planned)
	}
	if err != nil {
		return nil, 0, 0, err
	}
	if o.path != name { // nobody finds it again in a folder of its own
		n.Flushed = nil
	}
	last := int64(0)
	defer func() {
		o.close()
		if err != nil && !errors.Is(err, ErrOther) && last == 0 && n.From == nil && !n.Planned {
			_ = RemoveOnSFTP(client, o.path)
		}
	}()
	Progress(ctx)

	// rclone does the same. With the size, the library sends many parts at once.
	in, mode := &sized{Reader: n.Content, size: n.rest()}, fs.FileMode(0)
	if every != nil && o.born != nil {
		mode = modeOfNew(every, rightsOnSFTP(o.born))
	} else if n.From != nil {
		mode = n.From.Mode
	}
	last, err = n.writeFlushed(ctx, in, mode, func(in io.Reader) error {
		_, err := o.file.ReadFrom(in)
		return err
	}, o.flush)
	if err != nil {
		return nil, 0, 0, err
	}
	size := in.read
	if n.From != nil {
		size += n.From.At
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
	o.info, err = client.Lstat(o.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = rclone.ErrorObjectNotFound // nobody could know the file again if it came back
	case err != nil:
	case !o.info.Mode().IsRegular():
		err = errOther(n.Name)
	case o.info.Size() != size: // such as with a full disk, of which some servers say nothing
		err = fmt.Errorf("the copy is not the same as the source: it has %d bytes instead of %d", o.info.Size(), size)
	case !isAt(o.info.ModTime(), then):
		// Some servers set the time once more when a file is complete, or do not set that of an open file. But this can also be another
		// file by now, so the end of its content has to prove that it is the same one.
		if err = o.open(); err == nil {
			err = in.isEndOf(o.file, in.read, size, name)
		}
		proven := o.info.ModTime()
		if err == nil && setsTime {
			err = o.setTime(n.Time)
		}
		if err == nil {
			o.info, err = o.stat()
		}
		if err == nil && (o.info.Size() != size || !isAt(o.info.ModTime(), n.Time) && !isAt(o.info.ModTime(), proven)) {
			err = errOther(n.Name) // some servers answer only questions with a name
		}
	}
	if err == nil && (replaces != "" || n.Shuts != 0) {
		every, err = o.shut(replaces, n.Shuts, every)
	}
	if err == nil && o.path != name {
		err = o.leave(name)
	}
	if err != nil {
		return nil, 0, 0, err
	}
	has := rightsOnSFTP(o.info)
	if first = modeOfNew(every, has); n.From != nil && n.From.Mode != 0 {
		first = n.From.Mode
	}
	return o.info, first, has.mode, nil
}

// modeOfNew returns the mode of a file as every new one gets it there. every is what makeForUpload has returned, and has what the file has now.
func modeOfNew(every *Rights, has Rights) fs.FileMode {
	if every == nil || every.uid != has.uid { // else somebody else has shown a file of their own
		return has.mode
	}
	return every.mode&0o700 | every.forNew(every.gid == has.gid)
}

// makeForUpload makes an empty file and leaves it open. With replaces, nobody can read what is written into it who cannot read that
// file, and nobody at all whom shuts keeps out. every is what every new file gets there, or nil if this one has it too. When the file is
// complete, it needs shut, and leave if its path is not the name.
//
// A new file is open at first for whoever the server opens it for, and somebody who opens it in that moment would see what is written
// into it later. So the first one only shows what every new file gets, and the next one gets its mode together with the request.
func makeForUpload(client *pkgsftp.Client, name, replaces string, shuts fs.FileMode, planned bool) (o *openedOnSFTP, every *Rights, err error) {
	o, open, err := makeOnSFTP(client, name, os.O_EXCL)
	isForAll := replaces == "" && shuts == 0
	if !planned && isForAll && IsAnswerOfSFTP(err) && !errors.Is(err, os.ErrExist) && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		// Nothing has the name, so perhaps the server does not know that word. Without it, nothing is emptied that somebody puts there
		// in this moment.
		o, open, err = makeOnSFTP(client, name, 0)
	}
	if err != nil || isForAll || open.mode&forOthers == 0 {
		return o, nil, err
	}
	defer func() {
		if err != nil && o != nil {
			o.close()
		}
	}()
	may, err := allowedOnSFTP(client, replaces, shuts)
	if err != nil || may.was == nil && shuts == 0 {
		return o, nil, err
	}
	if may.mayHave(open) {
		// Some servers refuse this, and others say yes and do nothing. It is not needed.
		if err = o.file.Chmod(private); IsAnswerOfSFTP(err) {
			err = nil
		}
		return o, &open, err
	}
	isHidden := o.born == nil // some servers show a file only when it is complete
	o.close()
	complete, err := lookAtNew(client, name)
	if err != nil {
		return o, nil, err
	}
	if !isHidden {
		// Some servers take permissions away when a file is complete. But somebody else can have put this one there, so it must not add any.
		open.mode &= 0o700 | complete.forNew(open.gid == complete.gid)
		complete = open
	}
	isTaken, err := removeNew(client, name)
	mode := may.forUpload(complete.gid)
	if err == nil && !isTaken {
		var has Rights
		if o, has, err = makeWithMode(client, name, mode); err != nil {
			return o, nil, err // other clients send a mode with every new file, so the reason is another one
		}
		if isHidden = o.born == nil; !isHidden && may.mayHave(has) {
			return o, &complete, nil
		}
		// The server has not taken the mode, or shows only at the end whether it has.
		o.close()
		if isHidden {
			has, err = lookAtNew(client, name)
		}
		if err == nil {
			isTaken, err = removeNew(client, name)
		}
		if err == nil && !isTaken && isHidden && may.mayHave(has) {
			o, _, err = makeWithMode(client, name, mode)
			return o, &complete, err
		}
	}
	if err == nil {
		o, err = makeApart(client, name, isTaken, may, mode)
	}
	if errors.Is(err, ErrKeepsNone) && !isTaken && may.isAsOld(complete) {
		o, _, err = makeWithMode(client, name, mode)
	}
	return o, &complete, err
}

// replacedOnSFTP returns the permissions of the file that a new one will replace. If it has gone meanwhile, nobody else has any. They are
// nil if the server does not say them, which is no reason to close the new file.
func replacedOnSFTP(client *pkgsftp.Client, name string) (*Rights, error) {
	info, err := client.Lstat(name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return &Rights{}, nil
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%q is not a file any more", name)
	case !saysMode(info):
		return nil, nil
	}
	was := rightsOnSFTP(info)
	return &was, nil
}

// lookAtNew returns the permissions of a file that has just been completed, without its content.
func lookAtNew(client *pkgsftp.Client, name string) (Rights, error) {
	info, err := client.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		err = errOther(name)
	}
	if err != nil {
		return Rights{}, err
	}
	return rightsOnSFTP(info), nil
}

// removeNew deletes a file that is not needed any more. isTaken says that it stays, because the server lets nobody delete anything.
func removeNew(client *pkgsftp.Client, name string) (isTaken bool, err error) {
	err = RemoveOnSFTP(client, name)
	if isTaken = IsAnswerOfSFTP(err) && !errors.Is(err, os.ErrNotExist); isTaken || errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return isTaken, err
}

// shut closes a complete file for whoever may not read it, see makeForUpload: some servers give a file its permissions only at the end.
// every is what makeForUpload has returned, and what this file had until now if that is nil.
func (o *openedOnSFTP) shut(replaces string, shuts fs.FileMode, every *Rights) (*Rights, error) {
	has := rightsOnSFTP(o.info)
	if has.mode&forOthers == 0 {
		return every, nil
	}
	may, err := allowedOnSFTP(o.client, replaces, shuts)
	if err != nil || may.mayHave(has) {
		return every, err
	}
	if every == nil {
		every = &has
	}
	// Some servers say yes to a change of an open file, and do nothing. After a refusal the name counts for nothing, see change.
	for _, chmod := range []func() error{
		func() error { return o.chmod(private) },
		func() error { return o.byName(func() error { return o.client.Chmod(o.path, private) }) },
	} {
		if err := chmod(); err != nil {
			return nil, tooOpen(err)
		}
		info, err := o.client.Lstat(o.path)
		if err := o.compare(info, err); err != nil {
			return nil, err
		}
		if o.info = info; may.mayHave(rightsOnSFTP(info)) {
			return every, nil
		}
	}
	if may.isAsOld(has) && rightsOnSFTP(o.info).mode == has.mode { // see ErrKeepsNone
		return every, nil
	}
	return nil, ErrTooOpen
}

// leave gives a complete file its name that was made in a folder of its own, see makeApart.
func (o *openedOnSFTP) leave(name string) error {
	if o.file != nil { // some servers give an open file no other name
		err := o.file.Close()
		if o.file = nil; err != nil {
			return err
		}
	}
	if err := o.client.Rename(o.path, name); err != nil {
		return err
	}
	folder := path.Dir(o.path)
	o.path = name
	// Without its folder, the file is as good.
	if err := o.client.RemoveDirectory(folder); err != nil && !IsAnswerOfSFTP(err) {
		return err
	}
	return o.compare(o.client.Lstat(name))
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

// makeWithMode is makeOnSFTP for a file that is never open for more people than the mode says: the server gets that together with the
// request. Some servers ignore it, so whoever needs it has to look at what the file has.
func makeWithMode(client *pkgsftp.Client, path string, mode fs.FileMode) (o *openedOnSFTP, has Rights, err error) {
	defer sendWithMode(client, mode)()
	return makeOnSFTP(client, path, os.O_EXCL)
}

// sendWithMode puts a mode into every request for a new file that the client sends, until end is called. The library cannot do that:
// it ends each of these requests with the word that nothing is said about the file.
func sendWithMode(client *pkgsftp.Client, mode fs.FileMode) (end func()) {
	conn := reflect.ValueOf(client).Elem().FieldByName("clientConn").FieldByName("conn")
	out := (*io.WriteCloser)(conn.FieldByName("WriteCloser").Addr().UnsafePointer())
	lock := (*sync.Mutex)(conn.FieldByName("Mutex").Addr().UnsafePointer()) // held for each packet, and by Close
	lock.Lock()
	defer lock.Unlock()
	before := *out
	*out = withMode{before, mode}
	return func() {
		lock.Lock()
		defer lock.Unlock()
		*out = before
	}
}

type withMode struct {
	io.WriteCloser
	mode fs.FileMode
}

// Write gets one request at a time: its length, the kind, a number, the path with its length, what to do, and what is said about the file.
func (w withMode) Write(packet []byte) (int, error) {
	const open, create, hasMode = 3, 8, 4 // SSH_FXP_OPEN, SSH_FXF_CREAT, SSH_FILEXFER_ATTR_PERMISSIONS
	last := len(packet) - 8
	if last < 13 || packet[4] != open || binary.BigEndian.Uint32(packet[9:]) != uint32(last-13) ||
		binary.BigEndian.Uint32(packet[last:])&create == 0 || binary.BigEndian.Uint32(packet[last+4:]) != 0 {
		return w.WriteCloser.Write(packet)
	}
	more := binary.BigEndian.AppendUint32(bytes.Clone(packet), uint32(w.mode))
	binary.BigEndian.PutUint32(more, uint32(len(more)-4))
	binary.BigEndian.PutUint32(more[last+4:], hasMode)
	_, err := w.WriteCloser.Write(more)
	return len(packet), err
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

// isEndOf returns an error if an open file of a size has another end than what was read here. own is how much of that size was not there before.
func (s *sized) isEndOf(file io.ReaderAt, own, size int64, name string) error {
	if own != s.read {
		return errOther(name)
	}
	end := s.end[len(s.end)-int(min(own, int64(len(s.end)))):]
	found := make([]byte, len(end))
	_, err := file.ReadAt(found, size-int64(len(end)))
	if err == nil && !bytes.Equal(found, end) || err == io.EOF {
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
	case err != nil && err != io.EOF:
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
