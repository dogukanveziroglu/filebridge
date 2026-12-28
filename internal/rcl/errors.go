package rcl

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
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
	var aws awsError
	isAWS := errors.As(err, &aws)
	if isAWS {
		err = answer{err, aws}
	}
	switch {
	case code == wire.CodeRemoteAuthFailed && isAWS:
		return wire.Errorf(code, "the server refused the sign-in; check the access key and the secret key: %w", err)
	case code == wire.CodeRemoteAuthFailed:
		return wire.Errorf(code, "the server refused the sign-in: %w", err)
	case isFullBeforeTLS(err):
		return wire.Errorf(code, "the server refused the connection with the code 421; perhaps it takes no more connections at the moment: %w", err)
	}
	return wire.Errorf(code, "%w", err)
}

// awsError is an error that an S3 server has sent.
type awsError interface {
	error
	ErrorCode() string
	ErrorMessage() string
}

// answer is an error with the text that comes from the server. The S3 library puts the name of the
// request, the status and two ids in front of it, which are left out.
type answer struct {
	error
	from awsError
}

func (a answer) Error() string {
	before, _, isKnown := strings.Cut(a.error.Error(), "operation error ")
	if !isKnown {
		before = ""
	}
	code, message := a.from.ErrorCode(), a.from.ErrorMessage()
	if message == "" || message == code { // if the answer has no body, as to a HEAD request
		return before + "the server says " + strconv.Quote(code)
	}
	return before + "the server says " + strconv.Quote(message) + " (" + code + ")"
}

func (a answer) Unwrap() error { return a.error }

func errorCode(err error) wire.Code {
	// The network comes first: a connection blocked by a firewall is also a
	// "permission denied".
	var timeout net.Error
	switch {
	case isUnreachable(err), isFull(err): // the second is not in the first, because such a server has answered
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

// isUnreachable is true if there was no connection, if it was lost, or if the server says
// that it has no time now. The same request can work later.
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
	if errors.As(err, new(*smb2.TransportError)) { // it does not say what has happened
		return true
	}
	// The connection has ended while SSH was still agreeing on its keys. Many servers do that when too
	// many begin at the same time.
	if isHandshakeError(err) && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
		return true
	}
	// The server has closed the connection before its answer.
	var request *url.Error
	if errors.As(err, &request) && (errors.Is(request, io.EOF) || errors.Is(request, io.ErrUnexpectedEOF)) {
		return true
	}
	// Not 502 and 504: a gateway can also give up on the same large file each time.
	if status := httpStatus(err); status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		return true
	}
	// The SFTP library has no type for a request that it could not send.
	return errors.Is(err, io.EOF) && strings.Contains(err.Error(), "failed to send packet")
}

// fullTexts are what FTP servers say if they take no more connections. They name what there is too much of, because a text about too many
// failed sign-ins must not look like one of these: the queue would send the wrong password again and again.
var fullTexts = regexp.MustCompile(`(?i)(maximum number of (allowed )?|too many )(clients|connections|hosts|sessions|users)`)

// isFull reports whether an FTP server takes no more connections, from this computer or from anybody. Many servers for web pages allow
// only a few. ProFTPD says so in its answer to the password, with the code for a wrong one. The other code is for every end of a
// connection that the server wants, and the same request can work with the next one.
func isFull(err error) bool {
	const notLoggedIn = 530
	var said *textproto.Error
	return errors.As(err, &said) && (said.Code == closing || said.Code == notLoggedIn && fullTexts.MatchString(said.Msg)) || isFullBeforeTLS(err)
}

// isFullBeforeTLS reports whether an FTP server has answered the beginning of TLS as one does that takes no more connections, for example
// with "421 There are too many connections". The TLS library has only the first bytes of that, so the server can also have given another
// reason, such as that it does not let this computer in.
func isFullBeforeTLS(err error) bool {
	var plain tls.RecordHeaderError
	return errors.As(err, &plain) && string(plain.RecordHeader[:4]) == strconv.Itoa(closing)+" "
}

// signInTexts are errors without a type that mean a wrong user name or password, from
// sftp, smb and http. rclone has no common type for them; phase 1 completes the list.
var signInTexts = []string{
	"ssh: unable to authenticate",
	"The attempted logon is invalid",
	"HTTP Error: 401",
}

// signInCodes are what S3 servers say about a wrong or an old key, with the status 403.
var signInCodes = []string{"InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidToken", "ExpiredToken"}

func isSignInFailure(err error) bool {
	var aws awsError
	if errors.As(err, &aws) && slices.Contains(signInCodes, aws.ErrorCode()) {
		return true
	}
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
