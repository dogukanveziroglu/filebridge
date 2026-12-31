package rcl

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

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

// forUpload returns the mode with which the next version of the file can arrive, in the group that new files get: whoever can read r can
// read it, and only its owner can write.
func (r *Rights) forUpload(gid int) fs.FileMode {
	return private | r.mode&0o700 | r.forNew(gid == r.gid)&^0o022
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

// changeable is something whose bits can change.
type changeable interface {
	chmod(mode fs.FileMode) error
	close()
}

// ErrTooOpen means that a new file would be open to more people than the old one, or than a program wants.
var ErrTooOpen = errors.New("more people could read or change the new file than the old one")

// ErrKeepsNone is ErrTooOpen for a server that says yes and changes nothing, such as "rclone serve sftp", or for a disk
// without permissions. What such a server says of them means nothing.
var ErrKeepsNone = fmt.Errorf("%w, because the server keeps no permissions", ErrTooOpen)

// With returns the same permissions with other bits.
func (r *Rights) With(bits func(now fs.FileMode) fs.FileMode) *Rights {
	is := *r
	is.mode = bits(r.mode)
	return &is
}

// makeApart makes an empty file in a folder that only its owner can enter, for a server that opens new files for others whatever mode
// comes with the request. It leaves that folder when it is complete: some servers give an open file no other name, or change
// its permissions only at the end. RemoveApart deletes what a lost connection leaves there. isTaken says that another file has the place,
// because the server lets nobody delete anything. That goes to the folder and stays there. The error is ErrKeepsNone if the server says yes to
// a folder that is closed for others, and leaves it open.
func makeApart(client *pkgsftp.Client, name string, isTaken bool, may allowed, mode fs.FileMode) (o *openedOnSFTP, err error) {
	folder, newFile, openFile := apart(name)
	if err := client.Mkdir(folder); err != nil {
		return nil, err
	}
	info, err := client.Lstat(folder)
	if err != nil {
		return nil, err
	}
	// If somebody has put a link there meanwhile, that would lead to another folder. A folder can have a bit that gives its group to
	// all new files in it, and that stays.
	why := ErrTooOpen
	if before := info.Mode(); info.IsDir() {
		refused := client.Chmod(folder, before&^forOthers)
		if refused != nil && !IsAnswerOfSFTP(refused) {
			return nil, refused
		}
		if info, err = client.Lstat(folder); err != nil {
			return nil, err
		}
		if refused == nil && info.Mode() == before {
			why = ErrKeepsNone
		}
	}
	if !info.IsDir() || info.Mode()&forOthers != 0 {
		return nil, errors.Join(why, client.RemoveDirectory(folder))
	}
	if isTaken {
		if err := client.Rename(name, openFile); err != nil {
			return nil, err
		}
	}
	o, has, err := makeWithMode(client, newFile, mode)
	if err != nil {
		return nil, err
	}
	// The folder is enough, as long as nobody exchanges it. Some servers refuse to change an open file, or say yes and do nothing.
	for _, chmod := range []func() error{
		func() error { return o.file.Chmod(private) },
		func() error { return client.Chmod(newFile, private) },
	} {
		if err == nil && !may.mayHave(has) {
			if err = chmod(); err == nil || IsAnswerOfSFTP(err) {
				has, err = o.rights()
			}
		}
	}
	if err != nil && !IsAnswerOfSFTP(err) { // some servers say nothing of a file that is not complete
		o.close()
		return nil, err
	}
	return o, nil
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

// RemoveApart deletes what a lost connection can have left of PutNew beside the file that it was to make.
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

// SetMode gives a file other bits, which can depend on those that it has. As for TakeRights, its owner can read it in any case, and the
// error is ErrTooOpen if it has to stay open to more people. If somebody can do less with it, that is no error.
//
// If it is not the one that made describes, something else has its name, and stays as it is; the error is ErrOther. If made is nil, nobody
// knows. A disk can show the same file with another number, and a program can have set its time. So on the local disk, prove reads the open
// file then, and returns an error if it is not the right one.
func (b *Backend) SetMode(ctx context.Context, name string, made os.FileInfo, prove func(*os.File) error, to func(now fs.FileMode) fs.FileMode) error {
	file, err := b.open(ctx, name, made, prove)
	if err != nil {
		return err
	}
	defer file.close()
	now, err := file.rights()
	if err != nil {
		return err
	}
	_, err = takeRights(*now.With(to), file)
	return err
}

// Chmod gives a file or a folder other bits, because somebody has asked for that, and returns those that it has then. The
// error is errors.ErrUnsupported if the server knows or keeps no permissions. If it refuses, that is only an error if somebody
// can read the thing who should not: tar and others change permissions all the time, and nobody has lost anything by it. A
// folder keeps the bit that gives its group to everything in it.
func (b *Backend) Chmod(ctx context.Context, name string, to func(now fs.FileMode) fs.FileMode) (now fs.FileMode, err error) {
	if name, err = b.Path(name); err != nil {
		return 0, err
	}
	switch b.Fs.(type) {
	case *local.Fs, *sftp.Fs:
	default:
		return 0, errors.ErrUnsupported
	}
	info, err := b.lstat(ctx, name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return 0, errMissing(b.Fs, name)
	case err != nil:
		return 0, err
	case info.Mode()&os.ModeSymlink != 0:
		return 0, wire.Errorf(wire.CodeRemoteDenied, "%q is a link, and the permissions of what it leads to stay as they are", b.Shown(name))
	}
	before := info.Mode().Perm()
	mode := to(before)
	if mode == before {
		return before, nil
	}
	var said error
	if f, isSFTP := b.Fs.(*sftp.Fs); isSFTP && info.IsDir() {
		defer keepOpen(f)()
		client, now, err := askSFTP(ctx, f, name)
		if err == nil && !now.IsDir() { // nobody can open a folder for this, so only this last look protects what a link leads to
			err = errOther(name)
		}
		if err != nil {
			return 0, err
		}
		if said = client.Chmod(pathOnSFTP(f, name), info.Mode()&^os.ModePerm|mode); said != nil && !IsAnswerOfSFTP(said) {
			return 0, said
		}
	} else {
		var file changeable
		if f, isLocal := b.Fs.(*local.Fs); isLocal {
			file, err = openThing(ctx, pathOnDisk(f, name))
		} else {
			file, err = b.open(ctx, name, nil, nil)
		}
		if err != nil {
			return 0, err
		}
		defer file.close()
		special := fs.FileMode(0)
		if info.IsDir() {
			special = info.Mode() & (os.ModeSetgid | os.ModeSticky)
		}
		if said = file.chmod(mode | special); said != nil && !errors.As(said, new(*fs.PathError)) && !IsAnswerOfSFTP(said) {
			return 0, said
		}
	}
	if info, err = b.lstat(ctx, name); err != nil {
		return 0, err
	}
	now = info.Mode().Perm()
	reads := fs.FileMode(0o044)
	if info.IsDir() {
		reads = 0o055
	}
	switch {
	case now == before && said == nil:
		return 0, errors.ErrUnsupported // see ErrKeepsNone
	case now&^mode&reads != 0:
		return now, wire.Errorf(wire.CodeRemoteDenied, "the server does not close %q for others: %w", b.Shown(name), cmp.Or(said, errors.New("it has changed only a part")))
	}
	return now, nil
}

// TakeRights gives a file the owner, the group, the access list and the bits that another one has, and never
// more than those. It can be called again. If the file has to stay more open than the other one, the error is
// ErrTooOpen. If somebody can do less with it, warning says why. Its owner can read it in any case; otherwise
// nobody could prove it any more. before is what it had until then, or nil if the server does not say that. For made and prove, see
// SetMode.
func (b *Backend) TakeRights(ctx context.Context, was *Rights, name string, made os.FileInfo, prove func(*os.File) error) (before *Rights, warning string, err error) {
	file, err := b.open(ctx, name, made, prove)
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
	first, mode := now.mode, was.mode|0o400
	list := listWith(was.list, mode) // or the bits in it would open the file to others until the end, if somebody has asked for fewer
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
		if err == nil {
			err = takesPart(file, first, now.mode, mode)
		}
		return "", tooOpen(err)
	} else if now.mode != mode && warning == "" {
		warning = "the new file could not get the permissions of the old one"
	} else if now.uid != was.uid && warning == "" {
		warning = "the new file belongs to another account than the old one, and that one can perhaps do less with it"
	}
	return warning, nil
}

// takesPart is for a server that has said yes to a mode, and the file is still open to others. The error is ErrTooOpen if it keeps permissions all
// the same, and has taken over only a part of that mode. Whoever gives it the same mode again sees nothing change, so it also gets one that has
// something else for the owner alone.
func takesPart(file opened, first, now, mode fs.FileMode) error {
	const reads = 0o044
	if first&^now&reads != 0 {
		return ErrTooOpen
	}
	if err := file.chmod(mode ^ 0o100); err != nil {
		return err
	}
	other, err := file.rights()
	if err == nil && other.mode != now {
		err = ErrTooOpen
	}
	return firstOf(err, file.chmod(mode))
}

// tooOpen returns ErrTooOpen with the reason, if err comes from the server and not from a lost connection. Without a reason, the server has said
// yes and changed nothing.
func tooOpen(err error) error {
	if err == nil {
		return ErrKeepsNone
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

// saysTime reports whether an answer of an SFTP server has the time.
func saysTime(info os.FileInfo) bool { return info.ModTime().Unix() != 0 }

func (b *Backend) open(ctx context.Context, name string, made os.FileInfo, prove func(*os.File) error) (opened, error) {
	switch f := b.Fs.(type) {
	case *local.Fs:
		return openOnDisk(ctx, pathOnDisk(f, name), made, prove)
	case *sftp.Fs:
		done := keepOpen(f)
		client, info, err := askSFTP(ctx, f, name)
		if err == nil && !isStill(made, info) {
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

// ErrOther means that something else has the name of a file.
var ErrOther = errors.New("is not the same file any more")

func errOther(name string) error { return fmt.Errorf("%q %w", name, ErrOther) }

// openedOnSFTP opens the file as soon as something has to change. A request with a name follows a link, and somebody who can
// change the folder could put one there that leads to a private file of the user.
type openedOnSFTP struct {
	client *pkgsftp.Client
	path   string
	info   os.FileInfo   // what has the path
	born   os.FileInfo   // the file when it was made, or nil if nobody knows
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
	if IsAnswerOfSFTP(err) || err == nil && !(saysMode(info) && saysTime(info)) {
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
	o.err = o.compare(o.stat())
	return o.err
}

// compare returns an error if this is not the file that o describes.
func (o *openedOnSFTP) compare(now os.FileInfo, err error) error {
	if err == nil && o.info != nil && (!now.Mode().IsRegular() || now.Size() != o.info.Size() || !now.ModTime().Equal(o.info.ModTime())) {
		err = errOther(o.path)
	}
	return err
}

// change sends a change for the open file, or for its name if the server knows only that. After any other refusal the name counts for
// nothing: every server refuses to change a file of somebody else, who could then give the name to a file of the user.
func (o *openedOnSFTP) change(opened, byName func() error) error {
	err := o.open()
	if err == nil {
		err = opened()
	}
	if !isUnknownToSFTP(err) {
		return err
	}
	return o.byName(byName)
}

// byName sends a change for the name, right after a last look.
func (o *openedOnSFTP) byName(do func() error) error {
	if err := o.compare(o.client.Lstat(o.path)); err != nil {
		return err
	}
	return do()
}

func (o *openedOnSFTP) chmod(mode fs.FileMode) error {
	return o.change(func() error { return o.file.Chmod(mode) }, func() error { return o.client.Chmod(o.path, mode) })
}

func (o *openedOnSFTP) chown(uid, gid int) error {
	return o.change(func() error { return o.file.Chown(uid, gid) }, func() error { return o.client.Chown(o.path, uid, gid) })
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
