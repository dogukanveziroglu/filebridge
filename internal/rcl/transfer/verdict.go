package transfer

import (
	"errors"
	"net/http"
	"net/textproto"
	"os"
	system "runtime"
	"strings"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/backend/archive"
	"github.com/rclone/rclone/backend/cache"
	"github.com/rclone/rclone/backend/chunker"
	"github.com/rclone/rclone/backend/combine"
	"github.com/rclone/rclone/backend/compress"
	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/backend/ftp"
	"github.com/rclone/rclone/backend/hasher"
	"github.com/rclone/rclone/backend/local"
	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/backend/smb"
	"github.com/rclone/rclone/backend/union"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
)

// This file reads the answers of the servers to a rename. What is not known here is unclear.

// verdictOf is for an answer that a backend has returned. For WebDAV, see davVerdict.
func verdictOf(b *rcl.Backend, err error) verdict {
	switch b.Fs.(type) {
	case *local.Fs:
		return diskVerdict(err)
	case *sftp.Fs:
		return sftpVerdict(err)
	case *smb.Fs:
		return smbVerdict(err)
	case *ftp.Fs:
		return ftpVerdict(err)
	}
	return otherVerdict(err)
}

func sftpVerdict(err error) verdict {
	var status *pkgsftp.StatusError
	switch {
	case err == nil:
		return moved
	case errors.Is(err, fs.ErrorDirExists), errors.Is(err, fs.ErrorIsFile):
		return taken // rclone has looked, and sent no rename
	case errors.As(err, &status):
		switch status.FxCode() {
		case pkgsftp.ErrSSHFxNoConnection, pkgsftp.ErrSSHFxConnectionLost:
			return unclear
		case pkgsftp.ErrSSHFxFailure, pkgsftp.ErrSSHFxOpUnsupported:
			return impossible
		}
		return refused
	case errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrPermission):
		return refused
	}
	return unclear
}

// The answers of an SMB server that say that it has refused a rename. The library has names for them
// only inside. See [MS-ERREF], 2.3.1.
const (
	smbInvalidParameter = 0xC000000D
	smbInvalidRequest   = 0xC0000010
	smbNameInvalid      = 0xC0000033
	smbSharingViolation = 0xC0000043
	smbQuotaExceeded    = 0xC0000044
	smbLockConflict     = 0xC0000054
	smbDeletePending    = 0xC0000056
	smbDiskFull         = 0xC000007F
	smbWriteProtected   = 0xC00000A2
	smbNotSupported     = 0xC00000BB
	smbNotSameDevice    = 0xC00000D4
	smbNotEmpty         = 0xC0000101
	smbNameTooLong      = 0xC0000106
)

func smbVerdict(err error) verdict {
	var status *smb2.ResponseError
	switch {
	case err == nil:
		return moved
	case errors.Is(err, fs.ErrorDirExists), errors.Is(err, os.ErrExist):
		return taken
	case errors.Is(err, fs.ErrorCantDirMove): // between two shares
		return impossible
	case errors.As(err, &status):
		switch status.Code {
		case smbSharingViolation, smbLockConflict:
			return busy
		case smbNotSameDevice, smbNotSupported, smbInvalidRequest:
			return impossible
		case smbInvalidParameter, smbNameInvalid, smbQuotaExceeded, smbDeletePending, smbDiskFull,
			smbWriteProtected, smbNotEmpty, smbNameTooLong:
			return refused
		}
		return unclear
	case errors.Is(err, fs.ErrorDirNotFound), errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrPermission):
		return refused
	}
	return unclear
}

func ftpVerdict(err error) verdict {
	var status *textproto.Error
	switch {
	case err == nil:
		return moved
	case errors.Is(err, fs.ErrorDirExists), errors.Is(err, fs.ErrorIsFile):
		return taken
	case !errors.As(err, &status):
		return unclear
	}
	switch code := status.Code; {
	case code < 400, code == 421, code == 426:
		// The library expects one code, and calls all others an error. With the last two, the
		// server closes the connection.
		return unclear
	case code == 450:
		return busy
	case code == 550, code == 502, code == 504:
		return impossible // 550 can mean anything
	}
	return refused
}

// davVerdict goes by the answer to the MOVE itself. After it, rclone asks for the file at its new place,
// and an error of that question says nothing about the rename.
func davVerdict(status int, isSent bool, err error) verdict {
	switch {
	case !isSent && err != nil:
		if v := otherVerdict(err); v != unclear {
			return v
		}
		return unsent
	case !isSent, status == 0:
		return unclear
	case status/100 == 2:
		return moved
	case status == http.StatusPreconditionFailed:
		return taken
	case status == http.StatusMethodNotAllowed, status == http.StatusNotImplemented:
		return impossible
	}
	return refused
}

// otherVerdict is for all providers whose answers nobody has looked at. rclone may also have sent the
// rename several times.
func otherVerdict(err error) verdict {
	switch {
	case err == nil:
		return moved
	case errors.Is(err, fs.ErrorDirExists):
		return taken
	case errors.Is(err, fs.ErrorCantMove), errors.Is(err, fs.ErrorCantDirMove):
		return impossible
	}
	return unclear
}

// diskVerdict is about the local disk, which can also be one in a network. What is not in the list can
// be an error of the disk itself, or of its server.
func diskVerdict(err error) verdict {
	if err == nil {
		return moved
	}
	if errors.Is(err, os.ErrExist) {
		return taken
	}
	if number, ok := errors.AsType[syscall.Errno](err); ok && system.GOOS == "windows" {
		// Go takes some of its numbers for the same as others. That a server does not answer is for it as if nothing was there.
		if number == windowsBadNetPath || !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
			return windowsVerdict(uintptr(number))
		}
	}
	is := func(numbers ...syscall.Errno) bool {
		for _, number := range numbers {
			if errors.Is(err, number) {
				return true
			}
		}
		return false
	}
	switch {
	case is(syscall.EXDEV):
		return impossible
	case is(syscall.EBUSY):
		return busy
	case errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrPermission), errors.Is(err, errors.ErrUnsupported),
		is(syscall.EINVAL, syscall.ENAMETOOLONG, syscall.ENOSPC, syscall.EROFS, syscall.EDQUOT,
			syscall.EMLINK, syscall.ELOOP, syscall.ENOTDIR, syscall.EISDIR, syscall.ENOMEM):
		return refused
	}
	return unclear
}

// The numbers of Windows for a rename that it has refused. It has other ones than all other systems, and Go has no names for most of them
// there.
const (
	windowsInvalidFunction  = 1
	windowsNotSameDevice    = 17
	windowsWriteProtect     = 19
	windowsSharingViolation = 32 // but not for a folder with an open file in it, see reason
	windowsLockViolation    = 33
	windowsHandleDiskFull   = 39
	windowsNotSupported     = 50
	windowsBadNetPath       = 53
	windowsInvalidParameter = 87
	windowsDiskFull         = 112
	windowsInvalidName      = 123
	windowsBadPathname      = 161
	windowsBusy             = 170
	windowsNameTooLong      = 206
	windowsDirectory        = 267
	windowsDeletePending    = 303
	windowsTooManyLinks     = 1142
	windowsQuotaExceeded    = 1295
	windowsNotEnoughQuota   = 1816
)

// windowsVerdict is diskVerdict for a number of Windows.
func windowsVerdict(number uintptr) verdict {
	switch number {
	case windowsNotSameDevice:
		return impossible
	case windowsSharingViolation, windowsLockViolation, windowsBusy:
		return busy
	case windowsInvalidFunction, windowsWriteProtect, windowsHandleDiskFull, windowsNotSupported, windowsInvalidParameter, windowsDiskFull,
		windowsInvalidName, windowsBadPathname, windowsNameTooLong, windowsDirectory, windowsDeletePending,
		windowsTooManyLinks, windowsQuotaExceeded, windowsNotEnoughQuota:
		return refused
	}
	return unclear
}

// reason is the answer for the queue if a rename was refused and the thing is still at its old place.
func (r *renaming) reason(v verdict, err error) error {
	const stays = "it is still where it was"
	text := textOf(err)
	code := r.b.CodeOf(err)
	switch v {
	case taken:
		return queue.ErrExists
	case busy:
		if code != wire.CodeInUse {
			return refuse(wire.CodeInUse, "%q is in use: %s", r.b.Shown(r.from), text)
		}
		return certain(err)
	case impossible:
		switch r.b.Fs.(type) {
		case *local.Fs:
			return cannotMove("the two places are on different disks")
		case *sftp.Fs:
			return cannotMove("the server refused to move it and gave no reason; the two places can be on different disks, for example, or the disk is full; " + stays)
		}
		return cannotMove("the server cannot move it there: " + text + "; " + stays)
	}
	var status *pkgsftp.StatusError
	_, isLocal := r.b.Fs.(*local.Fs)
	switch {
	case errors.Is(err, syscall.EINVAL):
		return refuse(wire.CodeBadRequest, "%q cannot be moved into itself", r.b.Shown(r.from))
	case errors.As(err, &status) && status.FxCode() == pkgsftp.ErrSSHFxBadMessage:
		return refuse(wire.CodeRemoteError, "the server refused to move %q: it cannot be moved into itself, or the path is too long", r.from)
	case code == wire.CodeRemoteDenied && r.b.Any(isSMB):
		return refuse(code, "the server refused to move %q: you have no right to do that, or something in it is open", r.from)
	case code == wire.CodeRemoteDenied && system.GOOS == "windows" && isLocal: // it says "Access is denied" for both
		return refuse(code, "Windows has refused to move %q: perhaps a program has something in it open, or you have no right to do that", r.b.Shown(r.from))
	}
	return certain(err)
}

func textOf(err error) string {
	var known *wire.Error
	if errors.As(err, &known) {
		return known.Message
	}
	return err.Error()
}

// plain is the text of an error for the middle or the end of another one.
func (t *Files) plain(err error) string { return strings.TrimSuffix(textOf(t.runtime.Clean(err)), ".") }

// canMove returns an error if the backend cannot give a thing another place with one request.
func canMove(b *rcl.Backend) error {
	if b.Any(func(f fs.Fs) bool { return !f.Features().CanHaveEmptyDirectories }) {
		return cannotMove("this storage has no real folders and cannot rename anything; each file would have to be copied")
	}
	if b.Any(isComposed) {
		return cannotMove("this kind of connection keeps one file in several places, and moving them one after the other can lose it")
	}
	return nil
}

// isComposed is true for the wrappers that rename one file in several steps. If one of these fails,
// the file is lost, or an older one appears in its place. For cache and archive nobody has looked.
func isComposed(f fs.Fs) bool {
	switch f.(type) {
	case *union.Fs, *chunker.Fs, *compress.Fs, *cache.Fs, *archive.Fs:
		return true
	}
	return false
}

// isTop reports whether a path is the name of a share or a bucket, or of a part of a combine.
func isTop(b *rcl.Backend, path string) bool {
	return !strings.Contains(path, "/") && b.Any(func(f fs.Fs) bool {
		switch f.(type) {
		case *crypt.Fs, *hasher.Fs:
			return false // they have the features of what is below them, and other names
		}
		return isCombineRoot(f) || f.Root() == "" && f.Features().BucketBased
	})
}

func isCombineRoot(f fs.Fs) bool {
	_, ok := f.(*combine.Fs)
	return ok && f.Root() == ""
}

func isWebDAV(f fs.Fs) bool { _, ok := f.(*webdav.Fs); return ok }

// isRemote reports whether a backend sends its requests to a server, where they can arrive late.
func isRemote(f fs.Fs) bool {
	switch f.(type) {
	case *local.Fs, *crypt.Fs, *hasher.Fs, *combine.Fs: // the last three only pass them on
		return false
	}
	return true
}

// replacesFiles reports whether Move of a backend replaces what has the new name. Their DirMove does
// not, but a wrapper can have other names for folders than for files.
func replacesFiles(f fs.Fs) bool {
	switch f.(type) {
	case *local.Fs, *sftp.Fs, *smb.Fs, *ftp.Fs:
		return true
	}
	return false
}
