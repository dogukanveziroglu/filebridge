package rcl

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/cloudsoda/go-smb2"
	internxt "github.com/internxt/rclone-adapter/errors"
	"github.com/rclone/rclone/backend/union"
	webdav "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/fs"
	"golang.org/x/crypto/ssh"
)

func TestMapError(t *testing.T) {
	_, refused := net.Dial("tcp", closedPort(t))
	if refused == nil {
		t.Fatal("connected to a closed port")
	}

	tests := []struct {
		name string
		err  error
		want wire.Code
	}{
		{"closed port", &url.Error{Op: "Get", URL: "http://x", Err: refused}, wire.CodeRemoteUnreachable},
		{"unknown host", &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "x"}}, wire.CodeRemoteUnreachable},
		{"server that is off", &net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded}, wire.CodeRemoteUnreachable},
		{"firewall", &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EACCES)}, wire.CodeRemoteUnreachable},
		{"lost connection", &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, wire.CodeRemoteUnreachable},
		{"connection that Windows has lost", &net.OpError{Op: "read", Err: os.NewSyscallError("wsarecv", syscall.Errno(10054))}, wire.CodeRemoteUnreachable},
		{"connection that has ended for Windows", &net.OpError{Op: "write", Err: os.NewSyscallError("wsasend", syscall.Errno(10053))}, wire.CodeRemoteUnreachable},
		{"handshake that Windows has lost", fmt.Errorf("ssh: handshake failed: %w", os.NewSyscallError("wsarecv", syscall.Errno(10053))), wire.CodeRemoteUnreachable},
		{"silent server for Windows", &net.OpError{Op: "read", Err: os.NewSyscallError("wsarecv", syscall.Errno(10060))}, wire.CodeRemoteTimeout},
		{"silent server", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, wire.CodeRemoteTimeout},
		{"time limit", context.DeadlineExceeded, wire.CodeRemoteTimeout},

		{"no permission", &os.PathError{Op: "open", Path: "x", Err: syscall.EACCES}, wire.CodeRemoteDenied},
		{"no permission in rclone", fs.ErrorPermissionDenied, wire.CodeRemoteDenied},
		{"webdav 403", &webdav.Error{StatusCode: 403}, wire.CodeRemoteDenied},
		{"webdav 401", &webdav.Error{StatusCode: 401}, wire.CodeRemoteAuthFailed},
		{"webdav 500", &webdav.Error{StatusCode: 500}, wire.CodeRemoteError},
		{"http 401", errors.New("HTTP Error: 401 Unauthorized"), wire.CodeRemoteAuthFailed},
		{"ftp login", &textproto.Error{Code: 530, Msg: "Login incorrect."}, wire.CodeRemoteAuthFailed},
		{"ssh login", sshLoginError(t), wire.CodeRemoteAuthFailed},
		{"many tries at ftp", &textproto.Error{Code: 530, Msg: "Too many authentication failures"}, wire.CodeRemoteAuthFailed}, // no key helps
		{"ftp server that is full", &textproto.Error{Code: 421, Msg: "There are too many connections from your internet address."}, wire.CodeRemoteUnreachable},
		{"ProFTPD that is full", &textproto.Error{Code: 530, Msg: "Sorry, the maximum number of clients (2) from your host are already connected."}, wire.CodeRemoteUnreachable},
		{"ProFTPD that is full for everybody", &textproto.Error{Code: 530, Msg: "Sorry, the maximum number of allowed clients (30) are already connected."}, wire.CodeRemoteUnreachable},
		{"vsftpd ends a connection with TLS", fmt.Errorf("open: %w", tls.RecordHeaderError{Msg: "received record with version 3030", RecordHeader: [5]byte([]byte("500 O"))}), wire.CodeRemoteUnreachable},
		{"vsftpd ends the sign-in", fmt.Errorf("failed to make FTP connection to %q: %w", "a:21", tls.RecordHeaderError{RecordHeader: [5]byte([]byte("500 O"))}), wire.CodeRemoteError},
		{"a server without TLS", tls.RecordHeaderError{RecordHeader: [5]byte([]byte("220 F"))}, wire.CodeRemoteError},
		{"ftp server with too many users", &textproto.Error{Code: 530, Msg: "Too many users logged in, closing control connection"}, wire.CodeRemoteUnreachable},
		{"ftp server that locks an account", &textproto.Error{Code: 530, Msg: "Maximum number of login attempts exceeded."}, wire.CodeRemoteAuthFailed},
		{"ftp account that is locked", &textproto.Error{Code: 530, Msg: "Account locked: maximum number of failed logins reached."}, wire.CodeRemoteAuthFailed},
		{"sftp request not sent", fmt.Errorf("failed to send packet: %w", io.EOF), wire.CodeRemoteUnreachable},
		{"ssh cut at its start", fmt.Errorf("couldn't connect SSH: %w", fmt.Errorf("ssh: handshake failed: %w", io.EOF)), wire.CodeRemoteUnreachable},

		{"smb connection lost", &os.LinkError{Op: "rename", Old: "a", New: "b", Err: &smb2.TransportError{Err: io.EOF}}, wire.CodeRemoteUnreachable},
		{"no answer", &url.Error{Op: "Put", URL: "http://x", Err: io.EOF}, wire.CodeRemoteUnreachable},
		{"closed idle connection", &url.Error{Op: "Put", URL: "https://x/part", Err: errors.New("http: server closed idle connection")}, wire.CodeRemoteUnreachable},
		{"the same text outside a request", errors.New("http: server closed idle connection"), wire.CodeRemoteError},
		{"another error with the same words", &url.Error{Op: "Put", URL: "https://x/part", Err: errors.New("server says http: server closed idle connection")}, wire.CodeRemoteError},
		{"webdav 429", &webdav.Error{StatusCode: 429}, wire.CodeRemoteUnreachable},
		{"webdav 503", &webdav.Error{StatusCode: 503}, wire.CodeRemoteUnreachable},
		{"webdav 504", &webdav.Error{StatusCode: 504}, wire.CodeRemoteError},
		{"internxt 401", &internxt.HTTPError{Response: &http.Response{StatusCode: 401}, Operation: "login"}, wire.CodeRemoteAuthFailed},
		{"internxt 429", &internxt.HTTPError{Response: &http.Response{StatusCode: 429}, Operation: "list"}, wire.CodeRemoteUnreachable},

		{"file", fs.ErrorIsFile, wire.CodeNotAFolder},
		{"not found is never certain", fs.ErrorDirNotFound, wire.CodeRemoteError},
		{"not found by the system", os.ErrNotExist, wire.CodeRemoteError},
		{"anything else", io.EOF, wire.CodeRemoteError},
	}
	aboutServer := []string{
		"closed port", "unknown host", "server that is off", "firewall", "ssh cut at its start", "handshake that Windows has lost", "webdav 429", "webdav 503", "internxt 429",
		"ftp server that is full", "ProFTPD that is full", "ProFTPD that is full for everybody", "ftp server with too many users",
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrapped := fmt.Errorf("List: %w", tt.err)
			got := mapError(wrapped)
			message := plainly(wrapped).Error() // see TestErrorsInPlainWords
			if tt.want == wire.CodeRemoteAuthFailed {
				message = "the server refused the sign-in: " + message
			}
			if e := wantCode(t, got, tt.want); e.Message != message {
				t.Errorf("the message is %q, want %q", e.Message, message)
			}
			if !errors.Is(got, tt.err) {
				t.Error("the cause is lost")
			}
			if errors.As(got, new(wire.AboutServer)) != slices.Contains(aboutServer, tt.name) {
				t.Error("whether it is about the server alone is wrong")
			}
		})
	}

	// Only without an answer can a request itself be lost.
	b := &Backend{opening: &opening{}}
	for err, want := range map[error]bool{
		&url.Error{Op: "Move", URL: "http://x", Err: io.EOF}:                                 true,
		&net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}:        true,
		&url.Error{Op: "Move", URL: "http://x", Err: refused}:                                true,
		&webdav.Error{StatusCode: 503}:                                                       false,
		&webdav.Error{StatusCode: 504}:                                                       false,
		&url.Error{Op: "Move", URL: "http://x", Err: errors.New("timeout awaiting headers")}: false,
	} {
		if got := b.WasLost(fmt.Errorf("Move: %w", err)); got != want {
			t.Errorf("%v: the connection was lost: %v", err, got)
		}
	}

	for _, tt := range []struct {
		err  *smithyError
		want wire.Code
		text string
	}{
		{&smithyError{403, "InvalidAccessKeyId", "No such key."}, wire.CodeRemoteAuthFailed,
			`the server refused the sign-in; check the access key and the secret key: the server says "No such key." (InvalidAccessKeyId)`},
		{&smithyError{403, "SignatureDoesNotMatch", "Not the same."}, wire.CodeRemoteAuthFailed,
			`the server refused the sign-in; check the access key and the secret key: the server says "Not the same." (SignatureDoesNotMatch)`},
		{&smithyError{403, "InvalidClientTokenId", "Not valid."}, wire.CodeRemoteAuthFailed,
			`the server refused the sign-in; check the access key and the secret key: the server says "Not valid." (InvalidClientTokenId)`},
		{&smithyError{403, "AccessDenied", "Access Denied."}, wire.CodeRemoteDenied, `the server says "Access Denied." (AccessDenied)`},
		{&smithyError{403, "Forbidden", "Forbidden"}, wire.CodeRemoteDenied, `the server says "Forbidden"`},
		{&smithyError{401, "Whatever", ""}, wire.CodeRemoteAuthFailed, `the server refused the sign-in; check the access key and the secret key: the server says "Whatever"`},
		{&smithyError{404, "NoSuchBucket", "It does not exist"}, wire.CodeRemoteError, `the server says "It does not exist" (NoSuchBucket)`},
	} {
		got := mapError(fmt.Errorf("operation error S3: ListObjectsV2: %w", tt.err))
		if e := wantCode(t, got, tt.want); e.Message != tt.text {
			t.Errorf("the message is %q, want %q", e.Message, tt.text)
		}
		e := wantCode(t, mapError(fmt.Errorf("cannot read it: operation error S3: GetObject: %w", tt.err)), tt.want)
		if !strings.Contains(e.Message, "cannot read it: the server says") {
			t.Errorf("the message is %q, without what was tried", e.Message)
		}
		if !errors.Is(got, tt.err) {
			t.Errorf("%s: the cause is lost", tt.err.code)
		}
	}

	// Without an answer that somebody can read, the reason is somewhere inside.
	for err, want := range map[error]string{
		&smithyhttp.RequestSendError{Err: &url.Error{Op: "Put", URL: "http://x/bucket/key", Err: io.EOF}}:            "the service does not answer: it has closed the connection before the end of its answer",
		&smithy.DeserializationError{Err: errors.New("no number")}:                                                   "nobody can read the answer of the service: no number",
		&smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{}}, Err: context.Canceled}: "context canceled",
		errors.New("no key is known"): "no key is known",
	} {
		raw := fmt.Errorf("cannot read it: %w", &smithy.OperationError{ServiceID: "S3", OperationName: "GetObject", Err: err})
		if got := wantCode(t, mapError(raw), errorCode(raw)); got.Message != "cannot read it: "+want {
			t.Errorf("the message is %q, want %q", got.Message, want)
		}
	}
	// Where there was not even a connection, it does not matter what was tried.
	unsent := &smithy.OperationError{ServiceID: "S3", OperationName: "GetObject", Err: &smithyhttp.RequestSendError{Err: &url.Error{Op: "Put", URL: "http://x/bucket/key", Err: refused}}}
	if got := wantCode(t, mapError(fmt.Errorf("cannot read it: %w", unsent)), wire.CodeRemoteUnreachable); got.Message != plainDial(refused) {
		t.Errorf("the message is %q", got.Message)
	}
	closed := &smithy.OperationError{ServiceID: "S3", OperationName: "UploadPart",
		Err: &smithyhttp.RequestSendError{Err: &url.Error{Op: "Put", URL: "https://x/part", Err: errors.New("http: server closed idle connection")}}}
	if got := wantCode(t, mapError(fmt.Errorf("upload a part: %w", closed)), wire.CodeRemoteUnreachable); got.Message != "upload a part: the service does not answer: it has closed the connection before the end of its answer" {
		t.Errorf("the message is %q", got.Message)
	}
	// Somebody has put a text of his own around it.
	inside := Said(fmt.Errorf("operation error S3: GetObject: %w", &smithyError{403, "AccessDenied", "Access Denied."}))
	if got := wantCode(t, mapError(fmt.Errorf("the first one: %w", inside)), wire.CodeRemoteDenied); got.Message != `the first one: the server says "Access Denied." (AccessDenied)` {
		t.Errorf("the message is %q", got.Message)
	}
	if other := errors.New("of somebody else"); Said(other) != other || Said(nil) != nil {
		t.Error("an error of somebody else has another text")
	}

	// An SSH server that is full by itself says nothing of a sign-in that others share.
	full := fmt.Errorf("couldn't initialise SFTP: %w", &ssh.OpenChannelError{Reason: ssh.ResourceShortage, Message: "come back later"})
	if got := wantCode(t, mapError(full), wire.CodeRemoteUnreachable); !strings.Contains(got.Message, "come back later") || strings.Contains(got.Message, "sign-in") {
		t.Errorf("the message is %q", got.Message)
	}

	if err := mapError(nil); err != nil {
		t.Errorf("mapError(nil) = %#v", err)
	}
	known := wire.Errorf(wire.CodeTrustRequired, "trust me")
	if got := mapError(fmt.Errorf("couldn't connect: %w", known)); got != error(known) {
		t.Errorf("got %v, want the wire.Error from the chain", got)
	}
}

// The name of a file stands in many errors, and anybody can choose it. It must not decide what an error is: after a sign-in that
// is refused, all transfers of a connection wait until the user has done something, and nothing that the user does would help.
func TestNamesInErrors(t *testing.T) {
	texts := slices.Concat(signInTexts, notRenewed, noToken, renewalAdvice, []string{
		"google: could not find default credentials", "trust token expired, please reauth", "sign in failed: incorrect username or password",
		"unexpected status code (401) response while doing ", "HTTP error 401 (", "HTTP error 429 (", "failed to create session",
		"private key not found in the ssh-agent", "couldn't connect to ssh-agent", "ssh: not an encrypted key", "failed to read private key file",
		"failed to parse public key file", "failed to parse private key file", "this is not a certificate", "public key file is not a certificate",
		"unable to read cert file", "ssh: disconnect, too many authentication failures", "ssh: handshake failed",
		"couldn't initialise SFTP",
	})
	for _, text := range texts {
		for what, err := range map[string]error{
			"this computer":     fmt.Errorf("failed to open source object: %w", &os.PathError{Op: "open", Path: "/home/me/" + text + ".html", Err: os.ErrPermission}),
			"a move":            &os.LinkError{Op: "rename", Old: text, New: text + "2", Err: os.ErrPermission},
			"a server":          fmt.Errorf("cannot open %s: %w", text, fs.ErrorPermissionDenied),
			"one of several":    errors.Join(errors.New("cannot read "+text), fs.ErrorPermissionDenied),
			"a server's answer": &webdav.Error{StatusCode: http.StatusForbidden, Message: "no access to " + text},
		} {
			if got := mapError(err); wire.CodeOf(got) != wire.CodeRemoteDenied {
				t.Errorf("%s: %s, %v", what, wire.CodeOf(got), got)
			}
		}
	}
}

// An SMB server says in many ways that it does not let a user in, also one that has locked the account after too many wrong passwords.
func TestSignInRefusedBySMB(t *testing.T) {
	for what, code := range map[string]uint32{
		"wrong password": 0xC000006D, "restriction": 0xC000006E, "hours": 0xC000006F, "computer": 0xC0000070, "old password": 0xC0000071,
		"disabled": 0xC0000072, "kind of sign-in": 0xC000015B, "expired": 0xC0000193, "first password": 0xC0000224, "locked": 0xC0000234,
	} {
		refused := &smb2.ResponseError{Code: code}
		ticket := &smb2.InvalidResponseError{Message: "expected status: 0 or 0xC0000016, got " + strings.TrimPrefix(refused.Error(), "response error: ")}
		for _, err := range []error{refused, ticket} {
			if got := mapError(fmt.Errorf("couldn't connect SMB: %w", err)); wire.CodeOf(got) != wire.CodeRemoteAuthFailed {
				t.Errorf("%s: %s, %v", what, wire.CodeOf(got), got)
			}
		}
	}
	for what, code := range map[string]uint32{"no access": 0xC0000022, "no such share": 0xC00000CC} {
		if got := mapError(&smb2.ResponseError{Code: code}); wire.CodeOf(got) == wire.CodeRemoteAuthFailed {
			t.Errorf("%s: %v", what, got)
		}
	}
}

// What some services and libraries say in words of their own, or only as the text of another error.
func TestErrorsInOtherWords(t *testing.T) {
	ticket := &smb2.InvalidResponseError{Message: "expected status: 0 or 0xC0000016, got The attempted logon is invalid. This is either due to a bad username"}
	for err, want := range map[error]wire.Code{
		errors.New("mnemonic is required - please run: rclone config reconnect c_1:"):      wire.CodeRemoteAuthFailed, // Internxt
		errors.New("failed to get token - please run: rclone config reconnect c_1:"):       wire.CodeRemoteAuthFailed,
		errors.New("no refresh token found - run `rclone config reconnect`"):               wire.CodeRemoteAuthFailed,  // SugarSync
		errors.New("upload large error: couldn't fetch token: oauth2: cannot fetch token"): wire.CodeRemoteUnreachable, // Zoho
		errors.New("upload large error: couldn't fetch token: x: rclone config reconnect"): wire.CodeRemoteAuthFailed,
		ticket: wire.CodeRemoteAuthFailed, // of Kerberos
	} {
		if got := mapError(fmt.Errorf("NewFs: %w", err)); wire.CodeOf(got) != want {
			t.Errorf("%v: %s, want %s", err, wire.CodeOf(got), want)
		}
	}
}

// A union says of each of its connections what is wrong.
func TestSignInOfOneOfSeveral(t *testing.T) {
	refused := fmt.Errorf("c_nas: %w", sshLoginError(t))
	wantCode(t, mapError(union.Errors{errors.New("c_other: no space"), refused}), wire.CodeRemoteAuthFailed)
}

// The same with the library itself.
func TestWrongS3Key(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `<Error><Code>InvalidAccessKeyId</Code><Message>The key does not exist.</Message></Error>`)
	}))
	defer server.Close()
	s.add("c_s3", "s3", map[string]string{"provider": "Minio", "endpoint": server.URL, "access_key_id": "key-id-1", "secret_access_key": "key-secret-1"})
	for _, path := range []string{"", "bucket", "bucket/dir"} {
		_, err := r.List(t.Context(), "c_s3", path)
		const want = `the server refused the sign-in; check the access key and the secret key: the server says "The key does not exist." (InvalidAccessKeyId)`
		if e := wantCode(t, err, wire.CodeRemoteAuthFailed); e.Message != want {
			t.Errorf("%q: the message is %q", path, e.Message)
		}
	}
}

// What the library says about a request without a readable answer has the name of the request, a status and two ids. Nobody
// needs these.
func TestTextWithoutAnAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(w http.ResponseWriter)
		want   string
	}{
		"no answer": {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, "cannot read it: the service does not answer: it has closed the connection before the end of its answer"},
		"no list":   {func(w http.ResponseWriter) { _, _ = w.Write([]byte("<ListBucketResult><Name")) }, "cannot read it: nobody can read the answer of the service: "},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { c.answer(w) }))
			t.Cleanup(server.Close)
			client := s3.New(s3.Options{BaseEndpoint: &server.URL, UsePathStyle: true, Region: "us-east-1", Retryer: aws.NopRetryer{}, Credentials: aws.AnonymousCredentials{}})
			_, err := client.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: new("bucket")})
			if err == nil || !strings.Contains(err.Error(), "operation error S3: ListObjectsV2, https response error StatusCode") {
				t.Fatalf("the library says %v", err)
			}
			got := mapError(fmt.Errorf("cannot read it: %w", err))
			if text := got.Error(); !strings.Contains(text, c.want) {
				t.Errorf("got %q, want %q", text, c.want)
			}
			for _, raw := range []string{"operation error", "response error", "send failed", server.URL} {
				if strings.Contains(got.Error(), raw) {
					t.Errorf("got %q with %q", got, raw)
				}
			}
			if !errors.Is(got, err) {
				t.Error("the cause is lost")
			}
		})
	}
}

// smithyError is an error as the S3 library makes it from the answer of a server.
type smithyError struct {
	status        int
	code, message string
}

func (e *smithyError) Error() string {
	return fmt.Sprintf("https response error StatusCode: %d, RequestID: 1, HostID: 2, api error %s: %s", e.status, e.code, e.message)
}
func (e *smithyError) ErrorCode() string    { return e.code }
func (e *smithyError) ErrorMessage() string { return e.message }
func (e *smithyError) HTTPStatusCode() int  { return e.status }

// sshLoginError returns what the SSH library says about a wrong password.
// People who enter a server for the first time meet these, and most of them do not know what a syscall or a method of SSH is.
func TestErrorsInPlainWords(t *testing.T) {
	_, refused := net.Dial("tcp", closedPort(t))
	at := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 22}
	dial := func(why error) error {
		return fmt.Errorf("NewFs: couldn't connect SSH: %w", &net.OpError{Op: "dial", Net: "tcp", Addr: at, Err: why})
	}
	keyOf := func(why error) error { return fmt.Errorf("cannot read the key of the server nas.example:80: %w", why) }
	login := func(tried string) error {
		return fmt.Errorf("NewFs: couldn't connect SSH: ssh: handshake failed: %w", errors.New("ssh: unable to authenticate, attempted methods [none "+tried+"], no supported methods remain"))
	}
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"closed port", refused, "127.0.0.1 refuses connections at port "},
		{"no way", dial(os.NewSyscallError("connect", syscall.ENETUNREACH)), "no way leads to 192.0.2.7 from here; check the address"},
		{"server of this network that is off", dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), "192.0.2.7 cannot be reached; check the address, whether the server is on, and"},
		{"the same on a Mac", dial(os.NewSyscallError("connect", syscall.EHOSTDOWN)), "192.0.2.7 cannot be reached; check the address, whether the server is on, and"},
		{"silent", dial(os.ErrDeadlineExceeded), "192.0.2.7 does not answer at port 22; check the address and the port"},
		{"name that is not there", dial(&net.DNSError{Err: "no such host", Name: "nas.exmaple", IsNotFound: true}), `no server with the name "nas.exmaple" was found; check how it is written, and whether this computer is connected to the network`},
		{"no network", dial(&net.DNSError{Err: "read udp: connection refused", Name: "nas.example"}), `nobody could be asked where the server "nas.example" is`},
		{"port of a server that waits", keyOf(fmt.Errorf("ssh: handshake failed: %w", &net.OpError{Op: "read", Net: "tcp", Addr: at, Err: os.ErrDeadlineExceeded})),
			"something takes the connection there, but it does not answer as an SSH server does; check the port"},
		{"port of a web server", keyOf(fmt.Errorf("ssh: handshake failed: %w", io.EOF)), "the connection was closed before an SSH server has answered; check the port"},
		{"port of SSH for SMB", errors.New("connection error: invalid transport format"), "what answers there is no server for SMB; check the port"},
		{"wrong password", sshLoginError(t), "the server refused the sign-in: it does not take this password for this user name"},
		{"wrong password, asked for", login("keyboard-interactive"), "the server refused the sign-in: it does not take this password for this user name"},
		{"wrong key", login("publickey"), "the server refused the sign-in: it takes no key that it was offered for this user name"},
		{"wrong key and password", login("publickey password"), "the server refused the sign-in: it takes neither this key nor this password"},
		{"wrong password at SMB", fmt.Errorf("couldn't connect SMB: %w", errors.New("response error: The attempted logon is invalid. This is either due to a bad username or authentication information.")),
			"the server refused the sign-in: it does not take this password for this user name"},
		{"no list of the shares", &os.PathError{Op: "open", Path: "srvsvc", Err: os.ErrPermission}, "the server does not say which shares it has; enter the name of one as the folder"},
	} {
		var got *wire.Error
		if !errors.As(mapError(test.err), &got) || !strings.HasPrefix(got.Message, test.want) || !errors.Is(got, test.err) {
			t.Errorf("%s: %v", test.name, got)
		}
	}
	// What says more than that keeps its text, and so does a file with the name of the pipe that has the shares of an SMB server.
	for _, err := range []error{
		errors.New("ssh: unable to authenticate, attempted methods [none], no supported methods remain"),
		&os.PathError{Op: "open", Path: "media/srvsvc", Err: os.ErrPermission},
		&net.OpError{Op: "read", Net: "tcp", Addr: at, Err: os.NewSyscallError("read", syscall.ECONNRESET)},
		fmt.Errorf("couldn't connect SSH: %w", fmt.Errorf("ssh: handshake failed: %w", io.EOF)), // of a connection that has worked before
	} {
		if got := mapError(err); !strings.HasSuffix(got.Error(), err.Error()) {
			t.Errorf("%v became %v", err, got)
		}
	}
}

// A Mac that keeps filebridge from the network at home says the same as if the server were off, and only the settings of the system help.
func TestNetworkThatAMacKeepsFromUs(t *testing.T) {
	defer func(before bool) { asksForNetwork = before }(asksForNetwork)
	text := func(address string, why syscall.Errno) string {
		return plainDial(&net.OpError{Op: "dial", Net: "tcp", Addr: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(address)), Err: os.NewSyscallError("connect", why)})
	}
	const where = "System Settings, Privacy & Security, Local Network"
	for _, isMac := range []bool{true, false} {
		asksForNetwork = isMac
		for _, near := range []string{"10.1.2.3:22", "[fe80::1]:22"} {
			if got := text(near, syscall.EHOSTUNREACH); strings.Contains(got, where) != isMac {
				t.Errorf("on a Mac %v: %s", isMac, got)
			}
		}
		for _, got := range []string{text("203.0.113.7:22", syscall.EHOSTUNREACH), text("10.1.2.3:22", syscall.EHOSTDOWN)} {
			if strings.Contains(got, where) || !strings.Contains(got, "cannot be reached") {
				t.Errorf("on a Mac %v: %s", isMac, got)
			}
		}
	}
}

func sshLoginError(t *testing.T) error {
	t.Helper()
	server := testssh.Start(t, testssh.Config{})
	_, err := ssh.Dial("tcp", server.Addr(), &ssh.ClientConfig{
		User:            "nobody",
		Auth:            []ssh.AuthMethod{ssh.Password("wrong")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err == nil {
		t.Fatal("the login worked")
	}
	return err
}
