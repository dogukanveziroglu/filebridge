package rcl

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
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

	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/cloudsoda/go-smb2"
	httpclient "github.com/koofr/go-httpclient"
	"github.com/pkg/sftp"
	b2 "github.com/rclone/rclone/backend/b2/api"
	gofile "github.com/rclone/rclone/backend/gofile/api"
	"github.com/rclone/rclone/backend/opendrive"
	"github.com/rclone/rclone/backend/pixeldrain"
	webdav "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/fs"
	"golang.org/x/crypto/ssh"
)

// mapError turns an error of rclone or of the network into a wire.Error. A
// wire.Error in the chain is returned as it is. Anything unclear is remote_error.
//
// It never returns path_not_found: rclone also says "not found" for things it could
// not look at. Only listFolder can tell the two apart.
//
// openings are those that the work has used. They say which providers it is about; without them, nobody knows that.
func mapError(err error, openings ...*opening) error {
	if err == nil {
		return nil
	}
	if known := knownError(err); known != nil {
		return known
	}
	if ended := oauthError(err, openings...); ended != nil {
		return ended
	}
	if unusable := keyError(err, "this connection"); unusable != nil {
		return unusable
	}
	var status httpclient.InvalidStatusError // of Koofr. Its text has all headers of the answer, also cookies.
	if errors.As(err, &status) {
		says := strings.TrimSpace(fmt.Sprintf("the server says %d %s %s", status.Got, http.StatusText(status.Got), status.Content))
		err = reworded{err, strings.ReplaceAll(err.Error(), status.Error(), says)}
	}
	code := errorCode(err)
	var aws awsError
	isAWS := errors.As(err, &aws)
	err = plainly(Said(err))
	if isAboutServer(err) {
		err = wire.AboutServer{Err: err}
	}
	switch {
	case said(err, "couldn't initialise SFTP") != "" && (code == wire.CodeRemoteError || errors.Is(err, io.EOF)):
		// Some servers just end the session, for example with "ForceCommand /bin/false". A connection that is lost there looks like
		// that too, but rclone tries three times, and only the last error comes here. So the two tries before have failed as well.
		return wire.Errorf(wire.CodeRemoteError, "the sign-in has worked, but this server gives no files over SFTP; it can still lead to other servers: %w", err)
	case code == wire.CodeRemoteAuthFailed && isAWS:
		return wire.Errorf(code, "the server refused the sign-in; check the access key and the secret key: %w", err)
	case code == wire.CodeRemoteAuthFailed:
		return wire.Errorf(code, "the server refused the sign-in: %w", err)
	case isFullBeforeTLS(err):
		return wire.Errorf(code, "the server refused the connection with the code 421; perhaps it takes no more connections at the moment: %w", err)
	case hasNoChannel(err):
		return wire.Errorf(code, "the server has no room for one more at the moment: %w", err)
	case isBusy(err):
		if err.Error() == "" { // of Dropbox, if the answer has no body
			err = reworded{err, "it does not say why"}
		}
		return wire.Errorf(code, "the service has no time at the moment: %w", err)
	}
	return wire.Errorf(code, "%w", err)
}

// knownError returns the outermost error in err that can be shown as it is, or nil. One of a way gets its text here.
func knownError(err error) error {
	for at := err; at != nil; at = errors.Unwrap(at) {
		switch at := at.(type) {
		case *wire.Error:
			return at
		case *way.Error:
			return wayError(at)
		}
	}
	// One of several errors.
	if known := (*wire.Error)(nil); errors.As(err, &known) {
		return known
	}
	if failed := (*way.Error)(nil); errors.As(err, &failed) {
		return wayError(failed)
	}
	return nil
}

// said returns the text of err, or of an error that it wraps, if it begins with one of some texts, or "".
//
// rclone has no types for many errors, so their texts must do. Such a text counts only where an error begins with it: further
// inside it can be the name of a file, and that can be anything. A file called "HTTP Error: 401.html" that nobody may read would
// look like a wrong password then, and stop all transfers of its connection.
func said(err error, beginnings ...string) string {
	if err == nil {
		return ""
	}
	text := strings.TrimPrefix(err.Error(), "upload large error: ") // rclone puts only the text of another error behind that, for Zoho
	if slices.ContainsFunc(beginnings, func(beginning string) bool { return strings.HasPrefix(text, beginning) }) {
		return text
	}
	switch err := err.(type) {
	case interface{ Unwrap() error }:
		return said(err.Unwrap(), beginnings...)
	case interface{ Unwrap() []error }: // such as those of a union
		for _, err := range err.Unwrap() {
			if text := said(err, beginnings...); text != "" {
				return text
			}
		}
	}
	return ""
}

// keyError explains why the key of an SSH connection does not work, or returns nil if err is about something else. whose is how the
// text names the connection.
//
// An agent without the key is no refusal, because no server was asked. So transfers try again by themselves until somebody has
// given the key to the agent. Everything else needs the user.
func keyError(err error, whose string) error {
	says := func(beginnings ...string) bool { return said(err, beginnings...) != "" }
	code, advice := wire.CodeRemoteAuthFailed, ""
	switch {
	case errors.Is(err, way.ErrAgent):
		code, advice = wire.CodeRemoteUnreachable, "unlock the SSH agent, or confirm there that the key of this connection may be used"
	case says("private key not found in the ssh-agent"):
		code, advice = wire.CodeRemoteUnreachable, "the SSH agent does not have the key of this connection; add it with ssh-add"
	case says("couldn't connect to ssh-agent", "couldn't read ssh agent signers"):
		code, advice = wire.CodeRemoteUnreachable, "the SSH agent does not answer, and this connection takes its key from there; start the agent, and add the key with ssh-add"
	case errors.Is(err, x509.IncorrectPasswordError):
		advice = "the passphrase of this connection does not open its key; enter the right one"
	case errors.As(err, new(*ssh.PassphraseMissingError)):
		advice = "the key of this connection has a passphrase; enter it"
	case says("ssh: key is not password protected", "ssh: not an encrypted key"):
		advice = "this connection has a passphrase for its key, but the key has none, or is in a form that cannot be used here; if you have taken the passphrase off, enter any new one, and the old one is forgotten; if not, give the key that passphrase with ssh-keygen -p, which also writes it in the usual form"
	case says("failed to read private key file", "failed to read public key file", "unable to read cert file") && errors.Is(err, os.ErrDeadlineExceeded):
		code, advice = wire.CodeRemoteUnreachable, "the disk with the key file or the certificate of this connection does not answer; check that it is connected"
	case says("failed to read private key file", "failed to read public key file"):
		advice = "the key file of this connection is not there or cannot be read; put it back"
	case says("failed to parse public key file"):
		advice = "the public half of the key of this connection, beside its file with .pub at the end, is missing or damaged, and without it the key cannot be found in the SSH agent; put it back"
	case says("failed to parse private key file", "pem key not formatted properly"):
		advice = "the key of this connection is damaged, or in a form that cannot be used here; put the right file in its place"
	case isUnusableCertificate(err):
		advice = "the server refuses the key of this connection alone, and its certificate cannot be used; put the right certificate in its place"
	case hadTooManyTries(err):
		advice = "the server has ended the sign-in after too many tries; leave only the right key in the SSH agent, or add the connection again with its key file"
	default:
		return nil
	}
	return wire.Errorf(code, "%s: %w", strings.ReplaceAll(advice, "this connection", whose), err)
}

// isUnusableCertificate reports whether rclone could not even begin with the certificate of an SSH key.
func isUnusableCertificate(err error) bool {
	return said(err, "unable to read cert file", "unable to parse cert file", "public key provided is not a certificate",
		"public key file is not a certificate", "error generating cert signer") != ""
}

// hadTooManyTries reports whether an SSH server has ended the sign-in, because it was offered too many keys or passwords.
func hadTooManyTries(err error) bool {
	return strings.Contains(strings.ToLower(said(err, "ssh: disconnect, ")), "too many authentication failures")
}

// awsError is an error that an S3 server has sent.
type awsError interface {
	error
	ErrorCode() string
	ErrorMessage() string
}

// answer is an error of the S3 library with a text for people.
type answer struct {
	error
	text string
}

func (a answer) Error() string { return a.text }
func (a answer) Unwrap() error { return a.error }

// Said gives an error of the S3 library the text that comes from the server, or why there is none. The library puts the name
// of the request, the status, two ids and the address in front of it, which are left out. Whoever makes a wire.Error of such
// an error calls this before.
func Said(err error) error {
	if err == nil || errors.As(err, new(answer)) {
		return err
	}
	before, _, isKnown := strings.Cut(err.Error(), "operation error ")
	if !isKnown {
		before = ""
	}
	var aws awsError
	var request *smithy.OperationError
	var sent *url.Error
	var unread *smithy.DeserializationError
	switch {
	case errors.As(err, &aws):
		code, message := aws.ErrorCode(), aws.ErrorMessage()
		if message == "" || message == code { // if the answer has no body, as to a HEAD request
			return answer{err, before + "the server says " + strconv.Quote(code)}
		}
		return answer{err, before + "the server says " + strconv.Quote(message) + " (" + code + ")"}
	case !errors.As(err, &request):
		return err
	case errors.As(err, &sent):
		why := sent.Err.Error()
		if closedBeforeReply(sent) {
			why = "it has closed the connection before the end of its answer"
		}
		return answer{err, before + "the service does not answer: " + why}
	case errors.As(err, &unread) && unread.Err != nil:
		return answer{err, before + "nobody can read the answer of the service: " + unread.Err.Error()}
	}
	cause := request.Err
	if reply := (*smithyhttp.ResponseError)(nil); errors.As(cause, &reply) && reply.Err != nil {
		cause = reply.Err // the rest is a status and ids
	}
	return answer{err, before + cause.Error()}
}

func errorCode(err error) wire.Code {
	// The network comes first: a connection blocked by a firewall is also a
	// "permission denied".
	var timeout net.Error
	switch {
	case isUnreachable(err), isBusy(err), isFull(err): // the last two are not in the first, because such a server has answered
		return wire.CodeRemoteUnreachable
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		errors.As(err, &timeout) && timeout.Timeout(), errors.Is(err, windowsConnTimedOut):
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
	if isUnconnected(err) || hasNoTime(err) {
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
	if isLostOnWindows(err) {
		return true
	}
	if errors.As(err, new(*smb2.TransportError)) || isEndInPlainText(err) { // the first one does not say what has happened
		return true
	}
	// The server has closed the connection before its answer.
	var request *url.Error
	if errors.As(err, &request) && closedBeforeReply(request) {
		return true
	}
	// The SFTP library has no type for a request that it could not send.
	return errors.Is(err, io.EOF) && strings.Contains(err.Error(), "failed to send packet")
}

// The transport can notice that a reused connection was closed just before an upload. net/http keeps errServerClosedIdle private.
// Match only the transport's whole error, never a message from a server.
func closedBeforeReply(request *url.Error) bool {
	return errors.Is(request, io.EOF) || errors.Is(request, io.ErrUnexpectedEOF) ||
		request.Err != nil && request.Err.Error() == "http: server closed idle connection"
}

// The numbers of Windows for a connection that has ended or cannot be made. Go has the names from above there too, but the system never
// returns their numbers. No other system has such large ones.
const (
	windowsNetDown         = syscall.Errno(10050)
	windowsNetUnreachable  = syscall.Errno(10051)
	windowsNetReset        = syscall.Errno(10052)
	windowsConnAborted     = syscall.Errno(10053) // also if the server has ended it, and something was sent after that
	windowsConnReset       = syscall.Errno(10054)
	windowsConnTimedOut    = syscall.Errno(10060)
	windowsConnRefused     = syscall.Errno(10061)
	windowsHostDown        = syscall.Errno(10064)
	windowsHostUnreachable = syscall.Errno(10065)
)

// windowsBadNetPath is what Windows says if a computer with a shared folder does not answer.
const windowsBadNetPath = syscall.Errno(53)

// isMissing reports whether an error of a disk or a server says that there is nothing with a name. For Go, windowsBadNetPath says that too, but
// everything can still be there.
func isMissing(err error) bool {
	return errors.Is(err, os.ErrNotExist) && !errors.Is(err, windowsBadNetPath)
}

func isLostOnWindows(err error) bool {
	number, ok := errors.AsType[syscall.Errno](err)
	return ok && slices.Contains([]syscall.Errno{
		windowsNetDown, windowsNetUnreachable, windowsNetReset, windowsConnAborted, windowsConnReset, windowsConnRefused, windowsHostDown, windowsHostUnreachable,
	}, number)
}

// isUnconnected reports whether there was not even a connection.
func isUnconnected(err error) bool {
	if errors.As(err, new(*net.DNSError)) {
		return true
	}
	if op := (*net.OpError)(nil); errors.As(err, &op) && (op.Op == "dial" || op.Op == "socks connect") {
		return true
	}
	// It has ended while SSH was still agreeing on its keys. Many servers do that when too many begin at the same time.
	return isHandshakeError(err) && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isLostOnWindows(err))
}

// hasNoTime reports whether an answer over HTTP says that the server has no time now, or gets too many requests. 502 and 504 are not among
// them: a gateway can also give up on the same large file each time.
func hasNoTime(err error) bool {
	status := httpStatus(err)
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

// isAboutServer reports whether an error says nothing about the file or folder, see wire.AboutServer.
func isAboutServer(err error) bool {
	return isUnconnected(err) || hasNoTime(err) || isBusy(err) || isFull(err)
}

// fullTexts are what FTP servers say if they take no more connections. They name what there is too much of, because a text about too many
// failed sign-ins must not look like one of these: the queue would send the wrong password again and again.
var fullTexts = regexp.MustCompile(`(?i)(maximum number of (allowed )?|too many )(clients|connections|hosts|sessions|users)`)

// isFull reports whether a server is full: an FTP server takes no more connections, from this computer or from anybody. Many
// servers for web pages allow only a few. ProFTPD says so in its answer to the password, with the code for a wrong one. The other code is for every end of a
// connection that the server wants, and the same request can work with the next one.
func isFull(err error) bool {
	const notLoggedIn = 530
	var said *textproto.Error
	return errors.As(err, &said) && (said.Code == closing || said.Code == notLoggedIn && fullTexts.MatchString(said.Msg)) || isFullBeforeTLS(err) || hasNoChannel(err)
}

// hasNoChannel reports whether an SSH server has no room for one more in a connection. Where everything goes over one sign-in, the way says so with
// the same reason.
func hasNoChannel(err error) bool {
	var refused *ssh.OpenChannelError
	return errors.As(err, &refused) && refused.Reason == ssh.ResourceShortage
}

// isFullBeforeTLS reports whether an FTP server has answered the beginning of TLS as one does that takes no more connections, for example
// with "421 There are too many connections". The TLS library has only the first bytes of that, so the server can also have given another
// reason, such as that it does not let this computer in.
func isFullBeforeTLS(err error) bool {
	var plain tls.RecordHeaderError
	return errors.As(err, &plain) && string(plain.RecordHeader[:4]) == strconv.Itoa(closing)+" "
}

// isEndInPlainText reports whether vsftpd has ended a connection with TLS that was at work, for example because the one for the content was cut.
// It says why without TLS, "500 OOPS: ...", and the TLS library has only the first bytes of that. During the sign-in it can also mean a
// setting of the server that is wrong for good.
func isEndInPlainText(err error) bool {
	var plain tls.RecordHeaderError
	return errors.As(err, &plain) && string(plain.RecordHeader[:]) == "500 O" && !strings.Contains(err.Error(), "failed to make FTP connection")
}

// signInTexts are how errors without a type begin that mean a wrong user name, password or key. rclone has no common type for
// them, so this list is never complete.
var signInTexts = []string{
	"ssh: unable to authenticate",
	"HTTP Error: 401",
	"pd api: authentication failed", // Pixeldrain
	// Seafile
	"Unable to login with provided credentials",
	"Two factor auth token is",
}

// smbRefusals are parts of what an SMB server answers to a sign-in that it refuses, in the words of the library. With most of them the
// password can be right. But to send it again by itself changes nothing, and can keep an account locked.
var smbRefusals = []string{
	"The attempted logon is invalid",
	"some user account restriction has prevented successful authentication",
	"The user account has time restrictions",
	"may not be used to log on from the source workstation",
	"The user account password has expired",
	"The referenced account is currently disabled",
	"The user account has expired",
	"The user password must be changed",
	"The user account has been automatically locked",
	"A user has requested a type of logon",
}

// signInCodes are what S3 servers say about a wrong or an old key, with the status 403. The last one is from the service that gives the
// keys of a role.
var signInCodes = []string{"InvalidAccessKeyId", "SignatureDoesNotMatch", "InvalidToken", "ExpiredToken", "InvalidClientTokenId"}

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
	if e := (*opendrive.Error)(nil); errors.As(err, &e) {
		// Later it can mean that the session is over, which the right password would not change.
		return e.Info.Code == http.StatusUnauthorized && said(err, noSession) != ""
	}
	if e := (*b2.Error)(nil); errors.As(err, &e) {
		// Later it can be about the rights of the key.
		return e.Status == http.StatusUnauthorized && said(err, "failed to authorize account") != ""
	}
	if e := (gofile.Error{}); errors.As(err, &e) {
		return strings.HasPrefix(e.Status, "401 ") || strings.HasPrefix(e.Status, "error-") && strings.HasSuffix(strings.ToLower(e.Status), "token")
	}
	if e := (pixeldrain.APIError{}); errors.As(err, &e) {
		return e.StatusCode == "authentication_required"
	}
	smb := said(err, "response error: ", "invalid response error: expected status: ") // the second one is for a Kerberos ticket
	if slices.ContainsFunc(smbRefusals, func(refusal string) bool { return strings.Contains(smb, refusal) }) {
		return true
	}
	return said(err, signInTexts...) != ""
}

// HTTPStatus returns the status with which a server has refused a request, as far as its error says it, or 0.
func HTTPStatus(err error) int { return httpStatus(err) }

// httpStatus returns the status in an error of webdav, s3, Internxt or Koofr, or 0.
func httpStatus(err error) int {
	var koofr httpclient.InvalidStatusError
	if errors.As(err, &koofr) {
		return koofr.Got
	}
	var dav *webdav.Error
	if errors.As(err, &dav) {
		return dav.StatusCode
	}
	var aws interface{ HTTPStatusCode() int }
	if errors.As(err, &aws) {
		return aws.HTTPStatusCode()
	}
	var internxt interface{ StatusCode() int }
	if errors.As(err, &internxt) {
		return internxt.StatusCode()
	}
	return 0
}
