package rcl

import (
	"context"
	"errors"
	"os"
	"strings"

	ourNames "github.com/dogukanveziroglu/filebridge/internal/names"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	ftplib "github.com/jlaffaye/ftp"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
)

// IsLink reports whether something is a symbolic link, also if the server shows it as what it leads to. child is the name of something in
// it, or empty: some servers tell only by that. It is false if the server does not know links or does not say what is one, as over WebDAV.
// The error is path_not_found if one of the two is not there, and ErrUntold if an SMB server does not say what it has opened.
func (b *Backend) IsLink(ctx context.Context, path, child string) (isLink bool, err error) {
	name, err := b.Path(path)
	if err != nil {
		return false, err
	}
	var info os.FileInfo
	switch f := b.Fs.(type) {
	case *local.Fs:
		if info, err = os.Lstat(pathOnDisk(f, name)); err == nil {
			isLink = isLinkOnDisk(pathOnDisk(f, name), info.Mode())
		}
	case *sftp.Fs:
		info, isLink, err = b.lookOnSFTP(ctx, path)
		if isLink {
			err = nil // the target says enough
		} else if err == nil && info == nil {
			err = os.ErrNotExist
		}
	case *smb.Fs:
		if isShare(f, name) {
			return false, nil
		}
		if info, err = lstatOnSMB(b.opening.mark(ctx), f, name, true); err != nil {
			break
		}
		if isLink = info.Mode()&os.ModeSymlink != 0; !isLink && child != "" {
			if child, err = b.Path(path + "/" + child); err == nil {
				isLink, err = b.holdsOthers(b.opening.mark(ctx), f, child)
			}
		}
	case *ftp.Fs:
		var kind wire.EntryKind
		switch kind, err = b.KindOnFTP(ctx, path); {
		case err != nil:
		case kind == "":
			err = os.ErrNotExist
		case kind == wire.Folder:
			var conn *ftplib.ServerConn
			if conn, err = getFTPConnection(f, ctx); err == nil {
				isLink, err = (&FTPConnection{ctx: ctx, conn: conn}).looksLikeLink(b.FTPPath(name))
				putFTPConnection(f, &conn, err)
			}
		default:
			isLink = kind == wire.Link
		}
	}
	if errors.Is(err, os.ErrNotExist) || isStatus(err, smbNoFolder) {
		return false, errMissing(b.Fs, name)
	}
	return isLink, err
}

// isLinkOnDisk reports whether something on this computer leads to another place, see names.IsLink.
func isLinkOnDisk(name string, mode os.FileMode) bool { return ourNames.IsLink(name, mode) }

// holdsOthers reports whether an SMB server has noted what is in a folder, such as child, for another folder. Samba 4.17 to 4.19 say of a
// link to a folder that it is itself, but not of what is in there. If the link is further above, both are in the same other folder.
func (b *Backend) holdsOthers(ctx context.Context, f *smb.Fs, child string) (isLink bool, err error) {
	err = onSMB(ctx, f, child, func(share *smb2.Share, below string) error {
		ask := func(path string, options uint32) (string, error) {
			open, err := openOnSMB(share, path, smbReadAttributes, smbShareRead|smbShareWrite, options)
			if err != nil {
				return "", err
			}
			found, _, err := itsPath(open)
			return found, firstOf(err, open.Close())
		}
		path, _ := splitSMB(below)
		own, err := ask(path, 0) // 0: follows links
		if err != nil {
			return err
		}
		inside, err := ask(below, smbOpenLinks)
		if err != nil {
			return err
		}
		noted, _ := splitSMB(inside)
		isLink = noted != own
		return nil
	})
	if err != nil || !isLink {
		return false, err
	}
	// If this is a link itself, it says nothing about the folder.
	info, err := lstatOnSMB(ctx, f, child, true)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		err = ErrUntold
	}
	return err == nil, err
}

// looksLikeLink reports whether a folder on an FTP server is a link. ProFTPD says "dir" for one, but with the size, the mode and the
// permissions of the link, and only the list of the folder has its own. A real folder has no size there.
func (c *FTPConnection) looksLikeLink(path string) (bool, error) {
	if hasFacts, _ := c.HasFacts(); !hasFacts {
		return false, nil
	}
	answers, err := c.Send("MLST " + path)
	if err != nil {
		return false, err
	}
	var outside map[string]string
	for line := range strings.Lines(answers[0].Text) {
		if facts, _ := CutFTPFacts(strings.TrimSpace(line)); strings.EqualFold(facts["type"], "dir") && facts["size"] != "" {
			outside = facts
		}
	}
	if outside == nil {
		return false, nil
	}
	lines, err := c.List(FTPFacts, path)
	if err != nil {
		return false, err
	}
	for _, line := range lines {
		inside, _ := CutFTPFacts(line)
		if !strings.EqualFold(inside["type"], "cdir") {
			continue
		}
		for _, fact := range []string{"unix.mode", "perm", "unique"} {
			if inside[fact] != "" && outside[fact] != "" && inside[fact] != outside[fact] {
				return true, nil
			}
		}
	}
	return false, nil
}
