package rcl

import (
	"context"
	"errors"
	"os"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/cloudsoda/go-smb2"
	ftplib "github.com/jlaffaye/ftp"
	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
)

// IsSameFolder reports whether a folder is the one that is some steps above it, because a link on the way leads back, and whether anybody knows that. Two
// folders with the same names and times in them can also be a copy and its original, and only the server can tell. below begins with above.
func (b *Backend) IsSameFolder(ctx context.Context, above, below string) (isSame, isKnown bool, err error) {
	from := "" // the connection itself
	if above != "" {
		if from, err = b.Path(above); err != nil {
			return false, false, err
		}
	}
	to, err := b.Path(below)
	if err != nil {
		return false, false, err
	}
	switch f := b.Fs.(type) {
	case *local.Fs:
		var one, other os.FileInfo
		if one, err = os.Stat(pathOnDisk(f, from)); err == nil {
			other, err = os.Stat(pathOnDisk(f, to))
		}
		isSame, isKnown = err == nil && os.SameFile(one, other), err == nil
	case *sftp.Fs:
		err = b.WithSFTP(ctx, below, func(c *pkgsftp.Client, at func(string) string) (err error) {
			isSame, isKnown, err = isSameOnSFTP(c, at(from), at(to))
			return err
		})
	case *smb.Fs:
		if share, _, _ := strings.Cut(path.Join(f.Root(), from), "/"); share == "" { // the list of the shares is no folder
			return false, false, nil
		}
		rest := encodingOf(reflect.ValueOf(f)).FromStandardPath(strings.Trim(strings.TrimPrefix(to, from), "/"))
		err = onSMB(b.opening.mark(ctx), f, from, func(share *smb2.Share, one string) (err error) {
			isSame, isKnown, err = isSameOnSMB(share, one, strings.TrimPrefix(one+`\`+strings.ReplaceAll(rest, "/", `\`), `\`))
			return err
		})
	case *ftp.Fs:
		var conn *ftplib.ServerConn
		if conn, err = getFTPConnection(f, ctx); err != nil {
			break
		}
		c := &FTPConnection{ctx: ctx, conn: conn}
		var one, other string
		if one, err = c.unique(b.FTPPath(from), ""); err == nil && one != "" {
			other, err = c.unique(b.FTPPath(to), one)
		}
		putFTPConnection(f, &conn, err)
		isSame, isKnown = one == other, err == nil && one != "" && other != ""
		isSame = isSame && isKnown
	}
	if isMissing(err) || isStatus(err, smbNoFolder) {
		return false, false, errMissing(b.Fs, to)
	}
	return isSame, isKnown && err == nil, err
}

// isSameOnSFTP goes by the links on the way from one folder to one below it. If one leads somewhere else, only a server that says where a path ends after
// all links knows whether that is the same folder: one further above can lead there as well.
func isSameOnSFTP(c *pkgsftp.Client, above, below string) (isSame, isKnown bool, err error) {
	rest := strings.Trim(strings.TrimPrefix(below, above), "/")
	at, hasLink, isLost := above, false, false // isLost: nobody says what is a link, or where one leads
	for name := range strings.SplitSeq(rest, "/") {
		step := path.Join(at, name)
		target, err := c.ReadLink(step)
		switch {
		case err == nil && path.IsAbs(target):
			at, hasLink = path.Clean(target), true
			continue
		case err == nil:
			at, hasLink = path.Join(at, target), true
			continue
		case !IsAnswerOfSFTP(err):
			return false, false, err
		}
		at = step
		if status := (*pkgsftp.StatusError)(nil); errors.As(err, &status) && status.FxCode() == pkgsftp.ErrSSHFxOpUnsupported {
			isLost = true
		}
		info, err := c.Lstat(step)
		if err != nil && (!IsAnswerOfSFTP(err) || errors.Is(err, os.ErrNotExist)) {
			return false, false, err
		}
		if err == nil && info.Mode()&os.ModeSymlink != 0 { // and the server does not say where it leads
			hasLink, isLost = true, true
		}
	}
	switch {
	case !hasLink && !isLost:
		return false, true, nil
	case !isLost && at == path.Clean(above):
		return true, true, nil
	}
	var ends [2]string
	for i, path := range []string{above, below} {
		if ends[i], err = c.RealPath(path); err != nil {
			if IsAnswerOfSFTP(err) { // it does not know that
				err = nil
			}
			return false, false, err
		}
	}
	isSame = ends[0] == ends[1]
	return isSame, isSame || ends[1] != path.Join(ends[0], rest), nil // or it has only tidied up the text
}

// isSameOnSMB goes by the numbers that the server has for its files. They are those of its disk, and a link has the number of what it leads to.
func isSameOnSMB(share *smb2.Share, above, below string) (isSame, isKnown bool, err error) {
	type thing struct {
		id            uint64
		made, changed time.Time
	}
	ask := func(path string) (is thing, err error) {
		open, err := openOnSMB(share, path, smbReadAttributes, smbShareRead|smbShareWrite, 0) // 0: follows links
		if err != nil {
			return is, err
		}
		stat := (*smb2.FileStat)(reflect.ValueOf(open).Elem().FieldByName("fileStat").UnsafePointer())
		is.made, is.changed = stat.CreationTime, stat.ChangeTime
		_, is.id, err = itsPath(open)
		return is, firstOf(err, open.Close())
	}
	var all [3]thing
	for i, path := range []string{above, below, above} {
		if all[i], err = ask(path); isUnknownQuestion(err) || errors.Is(err, ErrUntold) {
			return false, false, nil
		} else if err != nil {
			return false, false, err
		}
	}
	one, other := all[0], all[1]
	switch noNumber := ^uint64(0); { // Windows says that for a disk with longer numbers, ReFS
	case one.id == 0 || one.id == noNumber || other.id == 0 || other.id == noNumber, one.id != all[2].id: // it makes up a new one each time
		return false, false, nil
	case one.id != other.id:
		return false, true, nil
	}
	// Each disk has numbers of its own, and another one can be mounted below the share. Two folders hardly have the same number and the same times.
	isSame = one.made.Equal(other.made) && one.changed.Equal(other.changed)
	return isSame, isSame, nil
}

// unique returns the identity of the folder itself from its listing, or "". The caller passes the known identity of an ancestor in above, if any.
func (c *FTPConnection) unique(path, above string) (string, error) {
	if hasFacts, _ := c.HasFacts(); !hasFacts {
		return "", nil
	}
	lines, err := c.List(FTPFacts, path)
	if err != nil {
		return "", err
	}
	return ftpFolderID(lines, above), nil
}

func ftpFolderID(lines []string, above string) string {
	var dot string
	dots := 0
	for _, line := range lines {
		facts, name := CutFTPFacts(line)
		if strings.EqualFold(facts["type"], "cdir") {
			return facts["unique"]
		}
		// After following the same link twice ProFTPD can call "." a link and still give the number of its target.
		// A different number could belong to the link itself, so only a match with a known folder proves anything.
		if name == "." {
			dots++
			if strings.EqualFold(facts["type"], "OS.unix=symlink") {
				dot = facts["unique"]
			}
		}
	}
	if dots == 1 && dot == above {
		return dot
	}
	return ""
}
