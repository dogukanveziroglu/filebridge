package rcl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
)

// This file is about who may read, change and start a file: the permissions of Unix, on the local disk and on
// SFTP servers. For all other backends the error is errors.ErrUnsupported. SMB, WebDAV and FTP servers give
// a new file what they give to every new file.

// Rights are the permissions of a file.
type Rights struct {
	mode     fs.FileMode // the nine bits, without those that give a program the rights of its owner
	uid, gid int
	// list is the access list of a file on a disk of Linux, or nil. With one, the bits of the group are the
	// limit for everybody in the list, and not what the group may do. Nobody can see it over SFTP.
	list []byte
}

// Equal reports whether both files have the same permissions.
func (r *Rights) Equal(other *Rights) bool {
	return other != nil && r.mode == other.mode && r.uid == other.uid && r.gid == other.gid && bytes.Equal(r.list, other.list)
}

// forNew returns the bits for everybody but the owner that a new file can have without being open to more people than r. Without the
// group or the access list of r, whoever they let in or shut out is one of the others for the new file, and some of those are
// in its group. So both get only what everybody could do before.
func (r *Rights) forNew(hasGroupAndList bool) fs.FileMode {
	if hasGroupAndList {
		return r.mode & forOthers
	}
	if r.list != nil {
		return 0 // it can shut out anybody
	}
	both := r.mode >> 3 & r.mode & 0o7
	return both<<3 | both
}

// private is the mode of a file that only its owner can read.
const private fs.FileMode = 0o600

// forOthers are the bits for everybody but the owner.
const forOthers fs.FileMode = 0o077

// opened is a file whose permissions change. A link in its place is not followed on the local disk.
type opened interface {
	rights() (Rights, error)
	chmod(mode fs.FileMode) error
	chown(uid, gid int) error
	setList(list []byte) error // nil takes it away
	close()
}

// ErrTooOpen means that a new file would be open to more people than the old one.
var ErrTooOpen = errors.New("more people could read or change the new file than the old one")

// MakePrivate makes an empty file for an upload that replaces the file old. rclone writes into it and keeps its
// permissions, so nobody can read the new content meanwhile who could not read the old one. mode is what
// SetMode needs to give it the permissions that every new file gets there, or 0 if it has them already.
func (b *Backend) MakePrivate(ctx context.Context, name, old string) (mode fs.FileMode, err error) {
	var first, now fs.FileMode // of every new file there, and of this one
	switch f := b.Fs.(type) {
	case *local.Fs:
		first, now, err = makePrivateOnDisk(pathOnDisk(f, name))
	case *sftp.Fs:
		first, now, err = b.makePrivateOnSFTP(ctx, f, name, old)
	default:
		err = errors.ErrUnsupported
	}
	if err != nil {
		return 0, err
	}
	if now&forOthers != 0 { // such as on a disk without permissions
		was, err := b.rightsOf(ctx, old)
		if err != nil {
			return 0, err
		}
		has, err := b.rightsOf(ctx, name)
		if err != nil {
			return 0, err
		}
		if was == nil || has == nil || now&^was.forNew(has.gid == was.gid && bytes.Equal(has.list, was.list))&forOthers != 0 {
			return 0, ErrTooOpen
		}
	}
	if first == now {
		return 0, nil
	}
	return first, nil
}

// makePrivateOnSFTP returns the mode that every new file gets there, and the one that the file has.
//
// The library cannot send the mode together with the request for the file. So a new file is open at first for whoever the
// server opens it for, and somebody who opens it in that moment would see what is written into it later.
func (b *Backend) makePrivateOnSFTP(ctx context.Context, f *sftp.Fs, name, old string) (first, now fs.FileMode, err error) {
	defer keepOpen(f)()
	client, _, err := askSFTP(ctx, f, name)
	if client == nil {
		return 0, 0, err
	}
	path := pathOnSFTP(f, name)
	open, closed, err := makeOnSFTP(client, path)
	if err != nil || open.mode&forOthers == 0 {
		return open.mode, closed.mode, err
	}
	was, err := b.rightsOf(ctx, old)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 0, err
	}
	if was == nil { // it has gone meanwhile, or the server does not say for whom it is open
		was = &Rights{}
	}
	if open.mode&^was.forNew(open.gid == was.gid)&forOthers == 0 {
		return open.mode, closed.mode, nil
	}
	if err = RemoveOnSFTP(client, path); err != nil && !IsAnswerOfSFTP(err) {
		return 0, 0, err
	}
	return makeApart(client, path, err != nil)
}

// makeOnSFTP makes an empty file and closes it for others. It returns the permissions before and after that. Some servers give a file
// its permissions only when it is complete. So it is opened once more for the change, see openedOnSFTP.
func makeOnSFTP(client *pkgsftp.Client, path string) (open, closed Rights, err error) {
	file, err := client.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return open, closed, err
	}
	if err := file.Close(); err != nil {
		return open, closed, err
	}
	info, err := client.Lstat(path)
	if err != nil {
		return open, closed, err
	}
	if !info.Mode().IsRegular() {
		return open, closed, errOther(path)
	}
	if open = rightsOnSFTP(info); open.mode&forOthers == 0 {
		return open, open, nil
	}
	o := &openedOnSFTP{client: client, path: path, info: info, done: func() {}}
	defer o.close()
	// Some servers refuse this, and others say yes and do nothing.
	if err := o.chmod(private); err != nil && !IsAnswerOfSFTP(err) {
		return open, closed, err
	}
	if info, err = client.Lstat(path); err != nil {
		return open, closed, err
	}
	return open, rightsOnSFTP(info), nil
}

// makeApart makes an empty file that nobody else could ever open: in a folder that only its owner can enter, from where it
// goes to its place. RemoveApart deletes what is left of that if the connection is lost meanwhile. isTaken says that another
// file has the place, because the server lets nobody delete anything. That goes to the folder and stays there.
func makeApart(client *pkgsftp.Client, name string, isTaken bool) (first, now fs.FileMode, err error) {
	folder, newFile, openFile := apart(name)
	if err := client.Mkdir(folder); err != nil {
		return 0, 0, err
	}
	info, err := client.Lstat(folder)
	if err != nil {
		return 0, 0, err
	}
	group := rightsOnSFTP(info).gid // which every new file gets there too
	// If somebody has put a link there meanwhile, that would lead to another folder. A folder can have a bit that gives its group to
	// all new files in it, and that stays.
	if info.IsDir() {
		if err := client.Chmod(folder, info.Mode()&^forOthers); err != nil && !IsAnswerOfSFTP(err) {
			return 0, 0, err
		}
		if info, err = client.Lstat(folder); err != nil {
			return 0, 0, err
		}
	}
	if !info.IsDir() || info.Mode()&forOthers != 0 {
		return 0, 0, errors.Join(ErrTooOpen, client.RemoveDirectory(folder))
	}
	if isTaken {
		if err := client.Rename(name, openFile); err != nil {
			return 0, 0, err
		}
	}
	open, closed, err := makeOnSFTP(client, newFile)
	if err != nil {
		return 0, 0, err
	}
	if err := client.Rename(newFile, name); err != nil {
		return 0, 0, err
	}
	// Without its folder, the file is as good.
	if err := client.RemoveDirectory(folder); err != nil && !IsAnswerOfSFTP(err) {
		return 0, 0, err
	}
	return open.mode&0o700 | open.forNew(open.gid == group), closed.mode, nil
}

// apart returns the names that makeApart uses for a temporary file: its folder, the file in there that nobody else could ever open,
// and the one that was in the place of that. They begin like the name of the temporary file, so whoever knows the one knows the
// others, and nothing of the user is called like that. But none begins with a dot, because some servers refuse that.
func apart(name string) (folder, newFile, openFile string) {
	above, last := path.Split(name)
	ending := path.Ext(last)
	begin := strings.TrimSuffix(strings.TrimPrefix(last, "."), ending)
	folder = above + begin + ".new" + ending
	return folder, folder + "/" + begin + ".new", folder + "/" + begin + ".open"
}

// RemoveApart deletes what a lost connection can have left of MakePrivate beside the file that it was to make.
func (b *Backend) RemoveApart(ctx context.Context, name string) error {
	f, ok := b.Fs.(*sftp.Fs)
	if !ok {
		return nil
	}
	folder, newFile, openFile := apart(name)
	defer keepOpen(f)()
	client, info, err := askSFTP(ctx, f, folder)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Mode()&os.ModeSymlink != 0:
		return nil // somebody else has made that, and it can lead to the files of the user
	}
	for _, file := range []string{newFile, openFile} {
		if err := RemoveOnSFTP(client, pathOnSFTP(f, file)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return client.RemoveDirectory(pathOnSFTP(f, folder))
}

// IsPrivate reports whether only its owner can read a file.
func (b *Backend) IsPrivate(ctx context.Context, name string) (bool, error) {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs:
	default:
		return false, nil // nobody knows
	}
	r, err := b.rightsOf(ctx, name)
	return r != nil && r.mode&forOthers == 0, err
}

// SetMode gives a file the bits that MakePrivate has returned.
func (b *Backend) SetMode(ctx context.Context, name string, mode fs.FileMode) error {
	file, err := b.open(ctx, name)
	if err != nil {
		return err
	}
	defer file.close()
	return file.chmod(mode)
}

// TakeRights gives a file the owner, the group, the access list and the bits that another one has, and never
// more than those. It can be called again. If the file has to stay more open than the other one, the error is
// ErrTooOpen. If somebody can do less with it, warning says why. Its owner can read it in any case; otherwise
// nobody could prove it any more. before is what it had until then, or nil if the server does not say that.
func (b *Backend) TakeRights(ctx context.Context, was *Rights, name string) (before *Rights, warning string, err error) {
	file, err := b.open(ctx, name)
	if err != nil {
		return nil, "", err
	}
	defer file.close()
	now, err := file.rights()
	if err != nil {
		return nil, "", err
	}
	if now.mode != 0 {
		before = &now
	}
	warning, err = takeRights(*was, file)
	return before, warning, err
}

func takeRights(was Rights, file opened) (warning string, err error) {
	now, err := file.rights()
	if err != nil {
		return "", err
	}
	mode, list := was.mode|0o400, was.list
	isOwn, hasList := now.uid == was.uid && now.gid == was.gid, bytes.Equal(now.list, list)
	if isOwn && hasList && now.mode == mode {
		return "", nil
	}
	if (!isOwn || !hasList) && now.mode&forOthers != 0 {
		// Until the end, the bits would be for another group or for another list.
		if err := file.chmod(private); err != nil && now.mode&^mode&forOthers != 0 {
			return "", tooOpen(err)
		}
	}
	if !isOwn {
		// Only root can give a file to another owner. Everybody can give it to a group of his own.
		if file.chown(was.uid, was.gid) != nil && now.gid != was.gid {
			_ = file.chown(now.uid, was.gid)
		}
		if now, err = file.rights(); err != nil { // some servers say yes and do nothing
			return "", err
		}
		if now.gid != was.gid {
			list, warning = nil, "the new file does not have the group of the old one, so fewer people can use it"
		}
	}
	if list != nil && !hasList && file.setList(list) != nil {
		list, warning = nil, "the new file does not have the access list of the old one, so fewer people can use it"
	}
	if list == nil && now.list != nil { // from its folder
		if err := file.setList(nil); err != nil {
			return "", err
		}
	}
	if warning != "" {
		cut := mode&0o700 | was.forNew(false)
		if cut == mode { // such as 0666: nobody has less than before
			warning = ""
		}
		mode = cut
	}
	err = file.chmod(mode)
	if now, lookErr := file.rights(); lookErr != nil {
		return "", lookErr
	} else if now.mode&^mode&forOthers != 0 {
		return "", tooOpen(err)
	} else if now.mode != mode && warning == "" {
		warning = "the new file could not get the permissions of the old one"
	} else if now.uid != was.uid && warning == "" {
		warning = "the new file belongs to another account than the old one, and that one can perhaps do less with it"
	}
	return warning, nil
}

// tooOpen returns ErrTooOpen with the reason, if err comes from the server and not from a lost connection.
func tooOpen(err error) error {
	if err == nil {
		return ErrTooOpen // the server says yes and does nothing
	}
	if !errors.As(err, new(*fs.PathError)) && !IsAnswerOfSFTP(err) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrTooOpen, err)
}

// rightsOf returns the permissions of a file on the local disk or on an SFTP server, or nil if the server does not say them.
func (b *Backend) rightsOf(ctx context.Context, name string) (*Rights, error) {
	info, err := b.lstat(ctx, name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a file any more", name)
	}
	return b.rightsIn(name, info)
}

// rightsIn returns the permissions of a file that info describes. They are nil if it is no file, because those of
// a link or a folder mean something else, or if nobody knows them there.
func (b *Backend) rightsIn(name string, info os.FileInfo) (*Rights, error) {
	if !info.Mode().IsRegular() {
		return nil, nil
	}
	switch f := b.Fs.(type) {
	case *local.Fs:
		return rightsOnDisk(pathOnDisk(f, name), info)
	case *sftp.Fs:
		if !saysMode(info) {
			return nil, nil
		}
		r := rightsOnSFTP(info)
		return &r, nil
	}
	return nil, nil
}

// saysMode reports whether an answer of an SFTP server has the mode. A server can leave it out, together with the owner.
func saysMode(info os.FileInfo) bool {
	stat, ok := info.Sys().(*pkgsftp.FileStat)
	return !ok || stat.Mode != 0
}

func (b *Backend) open(ctx context.Context, name string) (opened, error) {
	switch f := b.Fs.(type) {
	case *local.Fs:
		return openOnDisk(pathOnDisk(f, name))
	case *sftp.Fs:
		done := keepOpen(f)
		client, info, err := askSFTP(ctx, f, name)
		if err == nil && !info.Mode().IsRegular() {
			err = errOther(name)
		}
		if err != nil {
			done()
			return nil, err
		}
		return &openedOnSFTP{client: client, path: pathOnSFTP(f, name), info: info, done: done}, nil
	}
	return nil, errors.ErrUnsupported
}

func errOther(name string) error { return fmt.Errorf("%q is not the same file any more", name) }

// openedOnSFTP opens the file as soon as something has to change. A request with a name follows a link, and somebody who can
// change the folder could put one there that leads to a private file of the user.
type openedOnSFTP struct {
	client *pkgsftp.Client
	path   string
	info   os.FileInfo   // what has the path
	file   *pkgsftp.File // nil until something has changed
	err    error         // why it was not opened
	done   func()
}

func rightsOnSFTP(info os.FileInfo) Rights {
	r := Rights{mode: info.Mode().Perm()}
	if stat, ok := info.Sys().(*pkgsftp.FileStat); ok {
		r.uid, r.gid = int(stat.UID), int(stat.GID)
	}
	return r
}

// stat describes the open file. Some servers answer only questions with a name, or say more then.
func (o *openedOnSFTP) stat() (os.FileInfo, error) {
	info, err := o.file.Stat()
	if IsAnswerOfSFTP(err) || err == nil && !saysMode(info) {
		return o.client.Lstat(o.path)
	}
	return info, err
}

func (o *openedOnSFTP) rights() (Rights, error) {
	switch {
	case o.err != nil:
		return Rights{}, o.err
	case o.file == nil:
		return rightsOnSFTP(o.info), nil
	}
	info, err := o.stat()
	if err != nil {
		return Rights{}, err
	}
	return rightsOnSFTP(info), nil
}

// open opens what has the path now, and makes sure that this is still the file that o describes.
func (o *openedOnSFTP) open() error {
	if o.file != nil || o.err != nil {
		return o.err
	}
	if o.file, o.err = o.client.Open(o.path); o.err != nil {
		return o.err
	}
	now, err := o.stat()
	if err == nil && (!now.Mode().IsRegular() || now.Size() != o.info.Size() || !now.ModTime().Equal(o.info.ModTime())) {
		err = errOther(o.path)
	}
	o.err = err
	return err
}

func (o *openedOnSFTP) chmod(mode fs.FileMode) error {
	if err := o.open(); err != nil {
		return err
	}
	err := o.file.Chmod(mode)
	if isUnknownToSFTP(err) {
		return o.client.Chmod(o.path, mode)
	}
	return err
}

func (o *openedOnSFTP) chown(uid, gid int) error {
	if err := o.open(); err != nil {
		return err
	}
	err := o.file.Chown(uid, gid)
	if isUnknownToSFTP(err) {
		return o.client.Chown(o.path, uid, gid)
	}
	return err
}

func (o *openedOnSFTP) setList([]byte) error { return errors.ErrUnsupported }

func (o *openedOnSFTP) close() {
	if o.file != nil {
		_ = o.file.Close()
	}
	o.done()
}

func isUnknownToSFTP(err error) bool {
	var status *pkgsftp.StatusError
	return errors.As(err, &status) && status.FxCode() == pkgsftp.ErrSSHFxOpUnsupported
}
