package rcl

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe" // also for go:linkname

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	"github.com/rclone/rclone/backend/combine"
	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/backend/hasher"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// This file gives something on an SMB server another name, and makes sure before that the server does not move
// something else.
//
// A rename begins with a request that opens the thing. It says that it means a link itself, but Samba 4.20 and 4.21
// open what that leads to, and then they move that (tested with a proxy that makes a later version do the same). No
// version before 4.22 shows a link as one either. But every server can be asked for the path of what it has opened, and
// Samba answers with the one that it uses for the rename (read in the sources of 4.9 to 4.24, where both are fsp_name).
// So if this is the path of the request, a rename moves the thing itself, whatever it is: with "wide links", for
// example, a link has its own path there.
//
// The second difference to the library is that the server refuses the rename if something has the new name.

// ErrLeadsAway means that a name on an SMB or SFTP server is a link, and that the server would move what it leads to.
var ErrLeadsAway = errors.New("it is a link, and the server follows it")

// ErrUntold means that an SMB server does not say what it has opened, so nobody knows whether it has followed a
// link.
var ErrUntold = errors.New("the server does not say which file it has opened")

// RenameOnSMB gives a file or a folder another name in its share. If something has that name, the error is
// os.ErrExist, and if this is a link that the server follows, ErrLeadsAway. Whoever has just made the file himself says
// isOurs, and nobody asks about links. isSent is false if the server cannot have been asked for the rename. For all other
// backends the error is errors.ErrUnsupported.
func (b *Backend) RenameOnSMB(ctx context.Context, from, to string, isOurs bool) (isSent bool, err error) {
	f, ok := b.Fs.(*smb.Fs)
	if !ok {
		return false, errors.ErrUnsupported
	}
	share, _, _ := strings.Cut(path.Join(f.Root(), from), "/")
	newShare, newPath, _ := strings.Cut(path.Join(f.Root(), to), "/")
	if share != newShare {
		return false, fs.ErrorCantDirMove
	}
	newPath = strings.ReplaceAll(encodingOf(reflect.ValueOf(f)).FromStandardPath(newPath), "/", `\`)
	isDone := false
	err = onSMB(b.opening.mark(ctx), f, from, func(share *smb2.Share, below string) error {
		file, err := openOnSMB(share, below, smbDelete|smbReadAttributes, smbShareDelete, smbOpenLinks)
		if err != nil {
			return err
		}
		if !isOurs {
			err = staysHere(share, file, below)
		}
		if err == nil {
			isSent = true
			err = setInfo(file, &smbSet{class: smbRenameInfo, input: smbNewName(newPath)})
			isDone = err == nil
		}
		return firstOf(err, file.Close())
	})
	if isDone {
		return true, nil // whatever has become of the connection since
	}
	return isSent, err
}

// staysHere returns ErrLeadsAway or ErrUntold if a rename of what the server has opened could move something else than
// what has the path.
func staysHere(share *smb2.Share, file *smb2.File, path string) error {
	isLink, err := leadsAway(share, file, path)
	if isLink {
		return ErrLeadsAway
	}
	return err
}

// errOnlyAsked is the end of a rename that was only a question, if the server would move the folder itself.
var errOnlyAsked = errors.New("this was only a question")

// onlyAsks marks the context of a rename that is only a question.
type onlyAsks struct{}

// CheckLink returns ErrLeadsAway or ErrUntold if a rename of a file or a folder on an SMB or SFTP server would move what a
// link leads to, or nobody can tell. It changes nothing. A folder can also be behind wrappers. For everything else it asks
// nobody, and there is no error.
func (b *Backend) CheckLink(ctx context.Context, path string, kind wire.EntryKind) error {
	switch f := b.Fs.(type) {
	case *smb.Fs:
		path, err := b.Path(path)
		if err != nil {
			return err
		}
		return onSMB(b.opening.mark(ctx), f, path, func(share *smb2.Share, below string) error {
			file, err := openOnSMB(share, below, smbReadAttributes, smbShareRead|smbShareWrite|smbShareDelete, smbOpenLinks)
			if err != nil {
				return err
			}
			return firstOf(staysHere(share, file, below), file.Close())
		})
	case *sftp.Fs:
		follows, err := b.FollowsLink(ctx, path)
		if follows {
			return ErrLeadsAway
		}
		return err
	}
	// Only the backend below knows the name on the server, so the question goes the way of a rename. keepWhatLinksLeadTo
	// ends it there, for these backends. If it did not, the folder would get the name that it has.
	isWrapper := func(f fs.Fs) bool {
		switch f.(type) {
		case *crypt.Fs, *hasher.Fs, *combine.Fs:
			return true
		}
		return false
	}
	move := b.Fs.Features().DirMove
	if kind != wire.Folder || move == nil || !isWrapper(b.Fs) || b.Any(func(f fs.Fs) bool { return !isWrapper(f) && !asksForLinks(f) }) {
		return nil
	}
	path, err := b.Path(path)
	if err != nil {
		return err
	}
	if err = move(context.WithValue(ctx, onlyAsks{}, true), b.Fs, path, path); errors.Is(err, errOnlyAsked) {
		return nil
	}
	return err
}

// asksForLinks reports whether keepWhatLinksLeadTo looks for links in a backend that is behind a wrapper.
func asksForLinks(f fs.Fs) bool {
	switch f.(type) {
	case *smb.Fs, *sftp.Fs:
		return true
	}
	return false
}

// keepWhatLinksLeadTo makes sure that a folder which is moved through a wrapper, such as crypt or combine, is no link that
// the server follows. Only the backend below knows its name on the server, and every wrapper asks that one to move it. top is
// the backend that the packages below internal/rcl see, and they look themselves.
func (o *opening) keepWhatLinksLeadTo(top fs.Fs) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, f := range o.opened {
		if f == top {
			continue
		}
		b, features := &Backend{Fs: f, opening: o}, f.Features()
		switch f.(type) {
		case *smb.Fs:
			features.DirMove = func(ctx context.Context, src fs.Fs, from, to string) error {
				if src != f {
					return fs.ErrorCantDirMove
				}
				if ctx.Value(onlyAsks{}) != nil {
					return cmp.Or(b.CheckLink(ctx, from, wire.Folder), errOnlyAsked)
				}
				_, err := b.RenameOnSMB(ctx, from, to, false)
				if errors.Is(err, os.ErrExist) {
					return fs.ErrorDirExists
				}
				return err
			}
		case *sftp.Fs:
			move := features.DirMove
			features.DirMove = func(ctx context.Context, src fs.Fs, from, to string) error {
				err := b.CheckLink(ctx, from, wire.Folder)
				switch {
				case err != nil:
					return err
				case ctx.Value(onlyAsks{}) != nil:
					return errOnlyAsked
				}
				return move(ctx, src, from, to)
			}
		}
	}
}

// lstatOnSMB describes something on an SMB server without following a link. rclone always follows them, and Samba
// says that there is nothing if a link leads nowhere or out of the share. But a file that gets the name of such a
// link ends where the link leads to. With asksForPath, a link that the server follows all the same is one here too,
// and that costs one more request.
func lstatOnSMB(ctx context.Context, f *smb.Fs, name string, asksForPath bool) (info os.FileInfo, err error) {
	err = onSMB(ctx, f, name, func(share *smb2.Share, below string) error {
		file, err := openOnSMB(share, below, smbReadAttributes, smbShareRead|smbShareWrite, smbOpenLinks)
		if err != nil {
			return err
		}
		stat := *(*smb2.FileStat)(reflect.ValueOf(file).Elem().FieldByName("fileStat").UnsafePointer())
		if asksForPath && stat.Mode()&os.ModeSymlink == 0 {
			var isLink bool
			if isLink, err = leadsAway(share, file, below); isLink {
				stat.FileAttributes |= smbIsLink
			}
		}
		info = &stat
		return firstOf(err, file.Close()) // a file that is left open cannot be renamed
	})
	if err != nil {
		return nil, err
	}
	return info, nil
}

// leadsAway reports whether the server has opened something else than what has a path, because that is a link.
func leadsAway(share *smb2.Share, file *smb2.File, path string) (bool, error) {
	found, id, err := itsPath(file)
	if err != nil || found == path {
		return false, err
	}
	// The way to the thing can lead through a link, and some servers begin with the folder of the share on their disk. So
	// only the last part can tell, if the rest is the path of the folder.
	folder, name := splitSMB(path)
	foundFolder, foundName := splitSMB(found)
	noted, isSame, err := isSameFolder(share, folder, foundFolder)
	switch {
	case err != nil:
		return false, err
	case isSame && foundName == name:
		return false, nil
	case !isSame:
		if isIn, err := isInFolderBelow(share, noted, found, id); err != nil || isIn {
			return err == nil, err
		}
	}
	// The server can have found the name in other letters, and Samba gives another name to what has one that Windows does
	// not allow. A link to something beside it looks the same, but then the folder has that under both names.
	if id == 0 {
		return false, ErrUntold
	}
	list, err := allInSMBFolder(share, folder)
	if err != nil {
		return false, err
	}
	switch names := namesOnSMB(list, id); {
	case slices.Contains(names, foundName):
		return slices.Contains(names, name) || !strings.EqualFold(foundName, name), nil
	case len(names) > 1: // one of them is a link to the other
		return false, ErrUntold
	default:
		return len(names) == 0, nil
	}
}

// isInFolderBelow reports whether what has a path is not directly in a folder. A server on Linux can have a file with a
// backslash in its name. Samba shows it under another name, but its path looks as if it was in a folder that is there, or
// not. A link to something further below has such a path too.
func isInFolderBelow(share *smb2.Share, folder, path string, id uint64) (bool, error) {
	rest, isBelow := path, folder == ""
	if !isBelow {
		rest, isBelow = strings.CutPrefix(path, folder+`\`)
	}
	if !isBelow {
		return true, nil
	}
	if id == 0 {
		return false, ErrUntold
	}
	for {
		name, more, isFolder := strings.Cut(rest, `\`)
		if !isFolder {
			return false, nil
		}
		if !isPlainOnSMB(name) { // the server shows such a folder under another name, so nobody can look into this one
			return false, ErrUntold
		}
		folder, rest = strings.TrimPrefix(folder+`\`+name, `\`), more
		list, err := allInSMBFolder(share, folder)
		switch {
		case errors.Is(err, os.ErrNotExist), isStatus(err, smbNoFolder):
			return false, nil // nothing can be in there
		case err != nil:
			return false, err
		case len(namesOnSMB(list, id)) > 0:
			return true, nil
		}
	}
}

// isPlainOnSMB reports whether Samba shows a name as it is, and does not give it another one that Windows allows.
func isPlainOnSMB(name string) bool {
	return name != "" && !strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") &&
		!strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || strings.ContainsRune(`:*?"<>|`, r) || r == utf8.RuneError })
}

// namesOnSMB returns the names in a list that are those of one thing on the disk of the server. The list shows a link as what it
// leads to, so the names of links to the thing are among them.
func namesOnSMB(list []os.FileInfo, id uint64) (names []string) {
	for _, info := range list {
		if stat, ok := info.Sys().(*smb2.FileStat); ok && stat.FileId == id {
			names = append(names, info.Name())
		}
	}
	return names
}

// isSameFolder reports whether a path that the server has noted is that of a folder. folder can lead through links, and
// itsNoted is what the server has noted for it.
func isSameFolder(share *smb2.Share, folder, noted string) (itsNoted string, isSame bool, err error) {
	ask := func(path string) (string, uint64, error) {
		open, err := openOnSMB(share, path, smbReadAttributes, smbShareRead|smbShareWrite, 0) // 0: follows links
		if err != nil {
			return "", 0, err
		}
		found, id, err := itsPath(open)
		return found, id, firstOf(err, open.Close())
	}
	itsNoted, id, err := ask(folder)
	if err != nil || itsNoted == noted {
		return itsNoted, err == nil, err
	}
	// If the folder itself is a link, Samba 4.17 to 4.19 keep its name, but not in the paths of what is in there. The number
	// on the disk is the same.
	_, notedID, err := ask(noted)
	if errors.Is(err, os.ErrNotExist) || isStatus(err, smbNoFolder, smbNoName) {
		return itsNoted, false, nil
	}
	return itsNoted, err == nil && id != 0 && id == notedID, err
}

// firstOf is for what an open file was used for, and its end: if the first has failed, the second says nothing more.
func firstOf(err, last error) error {
	if err != nil {
		return err
	}
	return last
}

func splitSMB(path string) (folder, name string) {
	i := strings.LastIndex(path, `\`)
	return path[:max(i, 0)], path[i+1:]
}

// itsPath asks for the path of an open file, and for its number on the disk, which is 0 if the server has none.
func itsPath(file *smb2.File) (path string, id uint64, err error) {
	const idAt, pathAt = 64, 96 // [MS-FSCC], 2.4.2
	all, err := queryInfo(file, &smbQuery{kind: smbOfFile, class: smbAllInfo, length: smbMostInfo})
	if err == nil && len(all) >= pathAt {
		id = binary.LittleEndian.Uint64(all[idAt:])
		if path = smbText(all[pathAt:]); path != "" {
			return strings.Trim(path, `\`), id, nil
		}
	} else if err != nil && !isUnknownQuestion(err) {
		return "", 0, err
	}
	// By the specification, a server should leave the path out there, and later versions of Windows do.
	own, err := queryInfo(file, &smbQuery{kind: smbOfFile, class: smbNameInfo, length: smbMostInfo})
	if isUnknownQuestion(err) {
		err = ErrUntold
	}
	if err != nil {
		return "", 0, err
	}
	return strings.Trim(smbText(own), `\`), id, nil
}

// smbText reads a text with its length in front.
func smbText(data []byte) string {
	if len(data) < 4 {
		return ""
	}
	length := min(int(binary.LittleEndian.Uint32(data)), len(data)-4)
	text := make([]uint16, length/2)
	for i := range text {
		text[i] = binary.LittleEndian.Uint16(data[4+2*i:])
	}
	return string(utf16.Decode(text))
}

// isUnknownQuestion reports whether a server has refused to say something because it has no such answer. The numbers are
// from [MS-ERREF], 2.3.1.
func isUnknownQuestion(err error) bool {
	return isStatus(err, 0xC0000002, 0xC0000003, 0xC000000D, 0xC0000010, 0xC00000BB, 0xC0000148)
}

// What a server says of a path that cannot be there: this is no name, or a part of the way is no folder.
const (
	smbNoName   = 0xC0000033
	smbNoFolder = 0xC0000103
)

func isStatus(err error, codes ...uint32) bool {
	var status *smb2.ResponseError
	return errors.As(err, &status) && slices.Contains(codes, status.Code)
}

// The numbers of the protocol that are used here, see [MS-SMB2], 2.2.13, 2.2.37 and 2.2.39, and [MS-FSCC], 2.4 and 2.6.
const (
	smbReadAttributes = 0x00000080
	smbDelete         = 0x00010000
	smbShareRead      = 1
	smbShareWrite     = 2
	smbShareDelete    = 4
	smbOpenLinks      = 0x00200000 // and not what they lead to
	smbIsLink         = 0x400      // an attribute
	smbOfFile         = 1
	smbRenameInfo     = 10
	smbAllInfo        = 18
	smbNameInfo       = 48
	smbMostInfo       = 64 << 10 // for one unit of what the library calls credits
)

func openOnSMB(share *smb2.Share, path string, access, others, options uint32) (*smb2.File, error) {
	const impersonation, normal, onlyOpen = 2, 0x80, 1
	return createFile(share, path, &smbCreate{
		level: impersonation, access: access, attributes: normal, others: others, disposition: onlyOpen, options: options, name: path,
	}, false)
}

// The library has these requests only inside, and its own functions leave out the path or replace files. So these types
// have the same fields as its own (internal/smb2/request.go), and a test fails if it changes them.
type (
	smbHeader [6]uint64 // which the library fills

	smbCreate struct {
		_                                                smbHeader
		_, _                                             uint8
		level                                            uint32
		_                                                uint64
		access, attributes, others, disposition, options uint32
		name                                             string
		_                                                int
		_                                                []smbInput
	}

	smbQuery struct {
		_           smbHeader
		kind, class uint8
		length      uint32
		_, _        uint32
		_           unsafe.Pointer // the file
		_           smbInput
	}

	smbSet struct {
		_        smbHeader
		_, class uint8
		_        uint32
		_        unsafe.Pointer
		input    smbInput
	}

	smbInput interface {
		Size() int
		Encode(to []byte)
	}
)

//go:linkname createFile github.com/cloudsoda/go-smb2.(*Share).createFile
func createFile(s *smb2.Share, name string, request *smbCreate, follows bool) (*smb2.File, error)

//go:linkname queryInfo github.com/cloudsoda/go-smb2.(*File).queryInfo
func queryInfo(f *smb2.File, request *smbQuery) ([]byte, error)

//go:linkname setInfo github.com/cloudsoda/go-smb2.(*File).setInfo
func setInfo(f *smb2.File, request *smbSet) error

// smbNewName is what a rename says. The first byte would be 1 if the server should replace what has the name.
type smbNewName string

func (n smbNewName) Size() int { return 20 + 2*len(utf16.Encode([]rune(string(n)))) }

func (n smbNewName) Encode(to []byte) {
	text := utf16.Encode([]rune(string(n)))
	clear(to[:16])
	binary.LittleEndian.PutUint32(to[16:], uint32(2*len(text)))
	for i, char := range text {
		binary.LittleEndian.PutUint16(to[20+2*i:], char)
	}
}
