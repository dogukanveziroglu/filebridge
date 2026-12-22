package rcl

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"os"
	"strings"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/pkg/sftp"
	webdav "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/fs"
)

// mapError turns an error of rclone or of the network into a wire.Error. A
// wire.Error in the chain is returned as it is. Anything unclear is remote_error.
//
// It never returns path_not_found: rclone also says "not found" for things it could
// not look at. Only listFolder can tell the two apart.
func mapError(err error) error {
	if err == nil {
		return nil
	}
	var known *wire.Error
	if errors.As(err, &known) {
		return known
	}
	code := errorCode(err)
	if code == wire.CodeRemoteAuthFailed {
		return wire.Errorf(code, "the server refused the sign-in: %w", err)
	}
	return wire.Errorf(code, "%w", err)
}

func errorCode(err error) wire.Code {
	// The network comes first: a connection blocked by a firewall is also a
	// "permission denied".
	var timeout net.Error
	switch {
	case isUnreachable(err):
		return wire.CodeRemoteUnreachable
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.As(err, &timeout) && timeout.Timeout():
		return wire.CodeRemoteTimeout
	case isSignInFailure(err):
		return wire.CodeRemoteAuthFailed
	case errors.Is(err, os.ErrPermission), errors.Is(err, fs.ErrorPermissionDenied),
		httpStatus(err) == http.StatusForbidden:
		return wire.CodeRemoteDenied
	case errors.Is(err, fs.ErrorIsFile):
		return wire.CodeNotAFolder
	}
	return wire.CodeRemoteError
}

// isUnreachable is true if there was no connection, or if it was lost.
func isUnreachable(err error) bool {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && (op.Op == "dial" || op.Op == "socks connect") {
		return true
	}
	for _, lost := range []error{
		syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE,
		syscall.EHOSTUNREACH, syscall.ENETUNREACH,
		net.ErrClosed, sftp.ErrSSHFxConnectionLost,
	} {
		if errors.Is(err, lost) {
			return true
		}
	}
	// The SFTP library has no type for a request that it could not send.
	return errors.Is(err, io.EOF) && strings.Contains(err.Error(), "failed to send packet")
}

// signInTexts are errors without a type that mean a wrong user name or password, from
// sftp, smb and http. rclone has no common type for them; phase 1 completes the list.
var signInTexts = []string{
	"ssh: unable to authenticate",
	"The attempted logon is invalid",
	"HTTP Error: 401",
}

func isSignInFailure(err error) bool {
	const notLoggedIn = 530 // FTP
	var ftp *textproto.Error
	if errors.As(err, &ftp) && ftp.Code == notLoggedIn || httpStatus(err) == http.StatusUnauthorized {
		return true
	}
	text := err.Error()
	for _, s := range signInTexts {
		if strings.Contains(text, s) {
			return true
		}
	}
	return false
}

// httpStatus returns the status in an error of webdav or s3, or 0.
func httpStatus(err error) int {
	var dav *webdav.Error
	if errors.As(err, &dav) {
		return dav.StatusCode
	}
	var aws interface{ HTTPStatusCode() int }
	if errors.As(err, &aws) {
		return aws.HTTPStatusCode()
	}
	return 0
}
