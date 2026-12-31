package rcl

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	_ "unsafe" // for go:linkname

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	ftplib "github.com/jlaffaye/ftp"
	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/fs"
)

// rclone shows the list of a folder at an SFTP, FTP or SMB server only when it has all of it. If such a list never ends, nobody could end
// it before it has filled the memory. This file reads the same lists in parts, so that whoever gets them can count.

// maxNames is how many names the list of one folder can have, see also maxList. Tests use less.
var maxNames = 5_000_000

var errEndless = wire.Errorf(wire.CodeRemoteError, "the server has sent so many names for one folder that the list may have no end")

// listCount counts a list while it comes.
type listCount struct {
	names int
	size  int64
}

// add returns an error if there are too many names, or if they are too long together.
func (c *listCount) add(names, size int) error {
	c.names, c.size = c.names+names, c.size+int64(size)
	if c.names > maxNames || c.size > maxList {
		return errEndless
	}
	return nil
}

// eachPart passes on a list as it comes, or all of it if the backend knows no parts.
func eachPart(ctx context.Context, f fs.Fs, dir string, to fs.ListRCallback) error {
	if listP := f.Features().ListP; listP != nil {
		return listP(ctx, dir, to)
	}
	entries, err := f.List(ctx, dir)
	if err != nil {
		return err
	}
	return to(entries)
}

// List is List of the backend for work that needs what rclone makes of a folder, and nothing of what it leaves out.
func (b *Backend) List(ctx context.Context, dir string) (all fs.DirEntries, err error) {
	var count listCount
	err = eachPart(ctx, b.Fs, dir, func(entries fs.DirEntries) error {
		progress(ctx)
		for _, entry := range entries {
			if err := count.add(1, len(path.Base(entry.Remote()))); err != nil {
				return err
			}
		}
		all = append(all, entries...)
		return ctx.Err()
	})
	return all, err
}

// listInParts gives a backend the function for lists in parts that rclone has for others. Every layer above it asks for that, except union
// and chunker.
func listInParts(f fs.Fs) {
	switch f := f.(type) {
	case *sftp.Fs:
		f.Features().ListP = func(ctx context.Context, dir string, to fs.ListRCallback) error { return listOnSFTP(ctx, f, dir, to) }
	case *ftp.Fs:
		f.Features().ListP = func(ctx context.Context, dir string, to fs.ListRCallback) error { return listOnFTP(ctx, f, dir, to) }
	case *smb.Fs:
		f.Features().ListP = func(ctx context.Context, dir string, to fs.ListRCallback) error { return listOnSMB(ctx, f, dir, to) }
	}
}

// listOnSFTP is List of the backend (backend/sftp/sftp.go:1809). Unlike that, it ends when the server says nothing about one folder.
func listOnSFTP(ctx context.Context, f *sftp.Fs, dir string, to fs.ListRCallback) (err error) {
	c, err := getSFTPConnection(f, ctx)
	if err != nil {
		return fmt.Errorf("list: %w", err)
	}
	giveBack, at := lend(ctx, f, c), pathOnSFTP(f, dir)
	defer func() { giveBack(err) }()
	if at == "" {
		at = "."
	}
	encoding, skipsLinks := encodingOf(reflect.ValueOf(f)), isOn(f, "SkipLinks")
	err = readSFTPFolder(c.sftpClient, at, func(infos []os.FileInfo) error {
		entries := make(fs.DirEntries, 0, len(infos))
		for _, info := range infos {
			remote := path.Join(dir, encoding.ToStandardName(info.Name()))
			if mode := info.Mode(); !mode.IsRegular() && !mode.IsDir() {
				if skipsLinks {
					continue
				}
				// What a link leads to. If that is nowhere, the link itself is in the list.
				target, err := c.sftpClient.Stat(path.Join(at, info.Name()))
				if err == nil {
					info = target
				} else if !IsAnswerOfSFTP(err) {
					return err
				}
				progress(ctx)
			}
			if info.IsDir() {
				entries = append(entries, folderOnSFTP{fs.NewDir(remote, info.ModTime()), info.Mode()})
				continue
			}
			entries = append(entries, newSFTPObject(f, remote, info))
		}
		return to(entries)
	})
	if errors.Is(err, os.ErrNotExist) {
		return fs.ErrorDirNotFound
	} else if err != nil {
		return fmt.Errorf("error listing %q: %w", dir, err)
	}
	return nil
}

// The kinds of packets of SFTP.
const sftpReaddir, sftpStatus, sftpNames = 12, 101, 104

// folderOnSFTP is a folder with its permissions, which rclone does not keep.
type folderOnSFTP struct {
	*fs.Dir
	mode os.FileMode
}

// readSFTPFolder is ReadDir of the library, but passes on each answer of the server. It has no context: an answer that comes too late for
// the caller still says that a slow server works, and if none comes, lend cuts the connection.
func readSFTPFolder(c *pkgsftp.Client, at string, to func([]os.FileInfo) error) error {
	handle, err := openSFTPFolder(c, context.Background(), at)
	if err != nil {
		return err
	}
	defer func() { _ = closeSFTPFolder(c, handle) }()
	for {
		id, answer := nextSFTPRequest(c), make(chan sftpAnswer, 1)
		request := binary.BigEndian.AppendUint32([]byte{0, 0, 0, 0, sftpReaddir}, id) // the library puts the length in front
		request = append(binary.BigEndian.AppendUint32(request, uint32(len(handle))), handle...)
		if expectSFTPAnswer(c, answer, id) {
			if err := sendSFTPPacket(c, rawPacket(request)); err != nil {
				return err
			}
		}
		is := <-answer
		switch {
		case is.err != nil:
			return is.err
		case is.kind == sftpStatus:
			if err := plainSFTPError(readSFTPStatus(id, is.data)); err != nil && err != io.EOF {
				return err
			}
			return to(nil) // so that also an empty folder is an answer
		case is.kind != sftpNames || len(is.data) < 8:
			return wire.Errorf(wire.CodeRemoteError, "the server has sent something else than names of a folder")
		}
		var infos []os.FileInfo
		count, data := binary.BigEndian.Uint32(is.data[4:]), is.data[8:]
		for range count {
			var name string
			var about *pkgsftp.FileStat
			if name, data, err = readSFTPText(data); err != nil {
				return err
			}
			if _, data, err = readSFTPText(data); err != nil { // the same for people
				return err
			}
			if about, data, err = readSFTPAttributes(data); err != nil {
				return err
			}
			if name != "." && name != ".." {
				infos = append(infos, infoOfSFTP(about, path.Base(name)))
			}
		}
		if len(infos) == 0 {
			continue
		}
		if err := to(infos); err != nil {
			return err
		}
	}
}

// sftpAnswer has the fields of an answer in the library, and rawPacket is a request that it sends as it is.
type (
	sftpAnswer struct {
		kind uint8
		data []byte
		err  error
	}
	rawPacket []byte
)

func (p rawPacket) MarshalBinary() ([]byte, error) { return p, nil }

// listOnFTP is List of the backend (backend/ftp/ftp.go:940). The library knows no parts, but passes on what it gets.
func listOnFTP(ctx context.Context, f *ftp.Fs, dir string, to fs.ListRCallback) error {
	conn, err := getFTPConnection(f, ctx)
	if err != nil {
		return fmt.Errorf("list: %w", err)
	}
	giveBack, at := lendFTP(ctx, f, conn), path.Join(f.Root(), dir)
	files, isDoubtful, err := (&FTPConnection{ctx: ctx, conn: conn}).entriesOf(encodingOf(reflect.ValueOf(f)).FromStandardPath(at))
	giveBack(err)
	if err != nil {
		return ftpFolderError(pasvError(f, err))
	}
	if len(files) == 0 { // as for a folder that is not there
		entry, err := findOnFTP(f, ctx, at)
		if err != nil {
			return fmt.Errorf("list: %w", err)
		}
		if entry == nil || entry.Type != ftplib.EntryTypeFolder {
			return fs.ErrorDirNotFound
		}
	}
	if isDoubtful {
		return wire.Errorf(wire.CodeRemoteDenied, "the server shows nothing of what is in the folder %q, so the account may not look into it", at)
	}
	isExact := hasExactTimes(f)
	entries := make(fs.DirEntries, 0, len(files))
	for _, file := range files {
		ftpEntryToStandard(f, file)
		remote := path.Join(dir, file.Name)
		if file.Type == ftplib.EntryTypeFolder {
			entries = append(entries, fs.NewDir(remote, file.Time))
			continue
		}
		info := &ftp.FileInfo{Name: remote, Size: file.Size, ModTime: file.Time}
		*(*bool)(reflect.ValueOf(info).Elem().FieldByName("precise").Addr().UnsafePointer()) = isExact
		o := &ftp.Object{}
		value := reflect.ValueOf(o).Elem()
		*(**ftp.Fs)(value.FieldByName("fs").Addr().UnsafePointer()) = f
		*(*string)(value.FieldByName("remote").Addr().UnsafePointer()) = remote
		*(**ftp.FileInfo)(value.FieldByName("info").Addr().UnsafePointer()) = info
		entries = append(entries, o)
	}
	return to(entries)
}

// entriesOf returns what is in a folder. Some servers say nothing if the account may not look into it: the list is empty, or vsftpd
// shows the folder itself in place of what is in it. So these two answers need a proof, or a program that mirrors the folder would
// delete its copies. isDoubtful says that there is none.
func (c *FTPConnection) entriesOf(at string) (files []*ftplib.Entry, isDoubtful bool, err error) {
	if files, err = c.entries(at); err != nil || at == "" {
		return files, false, err
	}
	showsItself := len(files) == 1 && files[0].Name == path.Base(at)
	if len(files) > 0 && !showsItself || !CanSendFTP(at) {
		return files, false, nil
	}
	answers, err := c.Send("PWD")
	if err != nil {
		return nil, false, err
	}
	_, before, isKnown := strings.Cut(answers[0].Text, `"`)
	end := strings.LastIndex(before, `"`)
	if !answers[0].IsDone() || !isKnown || end < 0 {
		return files, false, nil // nobody could go back
	}
	if answers, err = c.Send("CWD " + at); err != nil {
		return nil, false, err
	} else if answers[0].Code == ftplib.StatusFileUnavailable {
		return nil, true, nil
	} else if !answers[0].IsDone() { // it does not know the command, or has no time, which says nothing about the folder
		return files, false, nil
	}
	if showsItself {
		if files, err = c.entries(""); err != nil {
			_ = c.conn.Quit() // or rclone could keep it
			return nil, false, err
		}
		isDoubtful = len(files) == 0
	}
	// rclone keeps the connection, and its paths can begin where that is. After an error that no server has sent it does not.
	answers, err = c.Send("CWD " + strings.ReplaceAll(before[:end], `""`, `"`))
	if err == nil && !answers[0].IsDone() {
		err = wire.Errorf(wire.CodeRemoteError, "the server does not go back to the folder in which it was: %s", answers[0])
	}
	return files, isDoubtful, err
}

// entries asks for a list in the way of the library, and counts it. An empty path means the current folder, which is not in it, and neither
// is the one above.
func (c *FTPConnection) entries(at string) ([]*ftplib.Entry, error) {
	output := (*io.Writer)(reflect.ValueOf(c.conn).Elem().FieldByName("options").Elem().FieldByName("debugOutput").Addr().UnsafePointer())
	before := *output
	*output = &counted{ctx: c.ctx}
	defer func() { *output = before }()
	files, err := c.conn.List(at)
	return slices.DeleteFunc(files, func(e *ftplib.Entry) bool { return e.Name == "." || e.Name == ".." }), err
}

// counted counts the lines of a list, and ends it when nobody wants it any more.
type counted struct {
	ctx context.Context
	listCount
}

func (c *counted) Write(part []byte) (int, error) {
	if c.ctx.Err() != nil {
		return 0, context.Cause(c.ctx)
	}
	progress(c.ctx)
	err := c.add(strings.Count(string(part), "\n"), len(part))
	more(c.ctx, int64(c.names)-3) // the folder itself, the one above it, and how large all of it is can be there too
	return len(part), err
}

// listOnSMB is List of the backend (backend/smb/smb.go:470).
func listOnSMB(ctx context.Context, f *smb.Fs, dir string, to fs.ListRCallback) (err error) {
	share, below, _ := strings.Cut(path.Join(f.Root(), dir), "/")
	if share == "" {
		entries, err := f.List(ctx, dir)
		if err != nil {
			return err
		}
		return to(entries)
	}
	c, err := getConnection(f, ctx, share)
	if err != nil {
		return err
	}
	defer func() { putConnection(f, &c, err) }()
	encoding := encodingOf(reflect.ValueOf(f))
	err = readSMBFolder(c.smbShare, strings.ReplaceAll(encoding.FromStandardPath(below), "/", `\`), func(infos []os.FileInfo) error {
		entries := make(fs.DirEntries, 0, len(infos))
		for _, info := range infos {
			name := encoding.ToStandardPath(strings.ReplaceAll(info.Name(), `\`, "/"))
			if info.IsDir() {
				entries = append(entries, fs.NewDir(path.Join(dir, name), info.ModTime()))
			} else {
				entries = append(entries, smbObject(f, share, below, name, info))
			}
		}
		return to(entries)
	})
	if os.IsNotExist(err) {
		return fs.ErrorDirNotFound
	}
	return err
}

// readSMBFolder is ReadDir of the library in parts.
func readSMBFolder(share *smb2.Share, at string, to func([]os.FileInfo) error) error {
	folder, err := share.Open(at)
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	for {
		infos, err := folder.Readdir(1000)
		if errors.Is(err, io.EOF) {
			return to(nil) // see readSFTPFolder
		} else if err != nil {
			return err
		}
		if err := to(infos); err != nil {
			return err
		}
	}
}

// allInSMBFolder is ReadDir of the library, but counts.
func allInSMBFolder(share *smb2.Share, at string) (all []os.FileInfo, err error) {
	var count listCount
	err = readSMBFolder(share, at, func(infos []os.FileInfo) error {
		for _, info := range infos {
			if err := count.add(1, len(info.Name())); err != nil {
				return err
			}
		}
		all = append(all, infos...)
		return nil
	})
	return all, err
}

// These are the parts of ReadDirContext in the library for SFTP. In it, both kinds of connections are the first fields of a client, so all
// three have the same address.

//go:linkname openSFTPFolder github.com/pkg/sftp.(*Client).opendir
func openSFTPFolder(c *pkgsftp.Client, ctx context.Context, path string) (handle string, err error)

//go:linkname closeSFTPFolder github.com/pkg/sftp.(*Client).close
func closeSFTPFolder(c *pkgsftp.Client, handle string) error

//go:linkname nextSFTPRequest github.com/pkg/sftp.(*Client).nextID
func nextSFTPRequest(c *pkgsftp.Client) uint32

//go:linkname expectSFTPAnswer github.com/pkg/sftp.(*clientConn).putChannel
func expectSFTPAnswer(c *pkgsftp.Client, answer chan<- sftpAnswer, id uint32) bool

//go:linkname sendSFTPPacket github.com/pkg/sftp.(*conn).sendPacket
func sendSFTPPacket(c *pkgsftp.Client, p interface{ MarshalBinary() ([]byte, error) }) error

//go:linkname readSFTPText github.com/pkg/sftp.unmarshalStringSafe
func readSFTPText(data []byte) (text string, rest []byte, err error)

//go:linkname readSFTPAttributes github.com/pkg/sftp.unmarshalAttrs
func readSFTPAttributes(data []byte) (about *pkgsftp.FileStat, rest []byte, err error)

//go:linkname readSFTPStatus github.com/pkg/sftp.unmarshalStatus
func readSFTPStatus(id uint32, data []byte) error

//go:linkname plainSFTPError github.com/pkg/sftp.normaliseError
func plainSFTPError(err error) error

//go:linkname infoOfSFTP github.com/pkg/sftp.fileInfoFromStat
func infoOfSFTP(about *pkgsftp.FileStat, name string) os.FileInfo

// And these are parts of the lists of rclone.

//go:linkname describeSFTPObject github.com/rclone/rclone/backend/sftp.(*Object).setMetadata
func describeSFTPObject(o *sftp.Object, info os.FileInfo)

//go:linkname ftpEntryToStandard github.com/rclone/rclone/backend/ftp.(*Fs).entryToStandard
func ftpEntryToStandard(f *ftp.Fs, entry *ftplib.Entry)

//go:linkname pasvError github.com/rclone/rclone/backend/ftp.(*Fs).pasvError
func pasvError(f *ftp.Fs, err error) error

//go:linkname ftpFolderError github.com/rclone/rclone/backend/ftp.translateErrorDir
func ftpFolderError(err error) error

//go:linkname smbObject github.com/rclone/rclone/backend/smb.(*Fs).makeEntryRelative
func smbObject(f *smb.Fs, share, folder, name string, info os.FileInfo) *smb.Object
