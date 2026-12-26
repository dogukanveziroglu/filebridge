package rcl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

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
	var first, now fs.FileMode
	switch f := b.Fs.(type) {
	case *local.Fs:
		first, now, err = makePrivateOnDisk(pathOnDisk(f, name))
	case *sftp.Fs:
		first, now, err = makePrivateOnSFTP(ctx, f, name)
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
		if now&^was.mode&forOthers != 0 {
			return 0, ErrTooOpen
		}
	}
	if first == now {
		return 0, nil
	}
	return first, nil
}

// makePrivateOnSFTP returns the mode that every new file gets there, and the one that the file has.
func makePrivateOnSFTP(ctx context.Context, f *sftp.Fs, name string) (first, now fs.FileMode, err error) {
	defer keepOpen(f)()
	client, _, err := askSFTP(ctx, f, name)
	if client == nil {
		return 0, 0, err
	}
	path := pathOnSFTP(f, name)
	file, err := client.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL)
	if err != nil {
		return 0, 0, err
	}
	if err := file.Close(); err != nil {
		return 0, 0, err
	}
	info, err := client.Lstat(path)
	if err != nil {
		return 0, 0, err
	}
	first = info.Mode().Perm()
	if first&forOthers == 0 {
		return first, first, nil
	}
	// Some servers refuse this, and others say yes and do nothing.
	if err := client.Chmod(path, private); err != nil && !IsAnswerOfSFTP(err) {
		return 0, 0, err
	}
	if info, err = client.Lstat(path); err != nil {
		return 0, 0, err
	}
	return first, info.Mode().Perm(), nil
}

// IsPrivate reports whether only its owner can read a file.
func (b *Backend) IsPrivate(ctx context.Context, name string) (bool, error) {
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs:
	default:
		return false, nil // nobody knows
	}
	r, err := b.rightsOf(ctx, name)
	return err == nil && r.mode&forOthers == 0, err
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
// nobody could prove it any more.
func (b *Backend) TakeRights(ctx context.Context, was *Rights, name string) (warning string, err error) {
	file, err := b.open(ctx, name)
	if err != nil {
		return "", err
	}
	defer file.close()
	return takeRights(*was, file)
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
	// Only root can give a file to another owner. Everybody can give it to a group of his own.
	if !isOwn && file.chown(was.uid, was.gid) != nil && now.gid != was.gid && file.chown(now.uid, was.gid) != nil {
		list, warning = nil, "the new file does not have the group of the old one, so fewer people can use it"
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
		// Whoever the group or the list let in or shut out is one of the others for the new file, and some of
		// those are in its group. So both get only what everybody could do before.
		both := mode >> 3 & mode & 0o7
		if was.list != nil {
			both = 0 // it can shut out anybody
		}
		cut := mode&0o700 | both<<3 | both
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

// rightsOf returns the permissions of a file on the local disk or on an SFTP server.
func (b *Backend) rightsOf(ctx context.Context, name string) (*Rights, error) {
	info, err := b.lstat(ctx, name)
	if err != nil {
		return nil, err
	}
	r, err := b.rightsIn(name, info)
	if err == nil && r == nil {
		err = fmt.Errorf("%q is not a file any more", name)
	}
	return r, err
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
		r := rightsOnSFTP(info)
		return &r, nil
	}
	return nil, nil
}

func (b *Backend) open(ctx context.Context, name string) (opened, error) {
	switch f := b.Fs.(type) {
	case *local.Fs:
		return openOnDisk(pathOnDisk(f, name))
	case *sftp.Fs:
		done := keepOpen(f)
		client, _, err := askSFTP(ctx, f, name)
		if err != nil {
			done()
			return nil, err
		}
		return openedOnSFTP{client, pathOnSFTP(f, name), done}, nil
	}
	return nil, errors.ErrUnsupported
}

type openedOnSFTP struct {
	client *pkgsftp.Client
	path   string
	done   func()
}

func rightsOnSFTP(info os.FileInfo) Rights {
	r := Rights{mode: info.Mode().Perm()}
	if stat, ok := info.Sys().(*pkgsftp.FileStat); ok {
		r.uid, r.gid = int(stat.UID), int(stat.GID)
	}
	return r
}

func (o openedOnSFTP) rights() (Rights, error) {
	info, err := o.client.Lstat(o.path)
	if err != nil {
		return Rights{}, err
	}
	return rightsOnSFTP(info), nil
}

func (o openedOnSFTP) chmod(mode fs.FileMode) error { return o.client.Chmod(o.path, mode) }
func (o openedOnSFTP) chown(uid, gid int) error     { return o.client.Chown(o.path, uid, gid) }
func (o openedOnSFTP) setList([]byte) error         { return errors.ErrUnsupported }
func (o openedOnSFTP) close()                       { o.done() }
