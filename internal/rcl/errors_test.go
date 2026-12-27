package rcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/cloudsoda/go-smb2"
	webdav "github.com/rclone/rclone/backend/webdav/api"
	"github.com/rclone/rclone/fs"
	"golang.org/x/crypto/ssh"
)

func TestMapError(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	_, refused := net.Dial("tcp", address)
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
		{"ftp server that is full", &textproto.Error{Code: 421, Msg: "There are too many connections from your internet address."}, wire.CodeRemoteUnreachable},
		{"ProFTPD that is full", &textproto.Error{Code: 530, Msg: "Sorry, the maximum number of clients (2) from your host are already connected."}, wire.CodeRemoteUnreachable},
		{"ProFTPD that is full for everybody", &textproto.Error{Code: 530, Msg: "Sorry, the maximum number of allowed clients (30) are already connected."}, wire.CodeRemoteUnreachable},
		{"ftp server with too many users", &textproto.Error{Code: 530, Msg: "Too many users logged in, closing control connection"}, wire.CodeRemoteUnreachable},
		{"ftp server that locks an account", &textproto.Error{Code: 530, Msg: "Maximum number of login attempts exceeded."}, wire.CodeRemoteAuthFailed},
		{"ftp account that is locked", &textproto.Error{Code: 530, Msg: "Account locked: maximum number of failed logins reached."}, wire.CodeRemoteAuthFailed},
		{"sftp request not sent", fmt.Errorf("failed to send packet: %w", io.EOF), wire.CodeRemoteUnreachable},
		{"ssh cut at its start", fmt.Errorf("couldn't connect SSH: %w", fmt.Errorf("ssh: handshake failed: %w", io.EOF)), wire.CodeRemoteUnreachable},

		{"smb connection lost", &os.LinkError{Op: "rename", Old: "a", New: "b", Err: &smb2.TransportError{Err: io.EOF}}, wire.CodeRemoteUnreachable},
		{"no answer", &url.Error{Op: "Put", URL: "http://x", Err: io.EOF}, wire.CodeRemoteUnreachable},
		{"webdav 429", &webdav.Error{StatusCode: 429}, wire.CodeRemoteUnreachable},
		{"webdav 503", &webdav.Error{StatusCode: 503}, wire.CodeRemoteUnreachable},
		{"webdav 504", &webdav.Error{StatusCode: 504}, wire.CodeRemoteError},

		{"file", fs.ErrorIsFile, wire.CodeNotAFolder},
		{"not found is never certain", fs.ErrorDirNotFound, wire.CodeRemoteError},
		{"not found by the system", os.ErrNotExist, wire.CodeRemoteError},
		{"anything else", io.EOF, wire.CodeRemoteError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wrapped := fmt.Errorf("List: %w", tt.err)
			got := mapError(wrapped)
			message := wrapped.Error()
			if tt.want == wire.CodeRemoteAuthFailed {
				message = "the server refused the sign-in: " + message
			}
			if e := wantCode(t, got, tt.want); e.Message != message {
				t.Errorf("the message is %q, want %q", e.Message, message)
			}
			if !errors.Is(got, tt.err) {
				t.Error("the cause is lost")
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

	if err := mapError(nil); err != nil {
		t.Errorf("mapError(nil) = %#v", err)
	}
	known := wire.Errorf(wire.CodeTrustRequired, "trust me")
	if got := mapError(fmt.Errorf("couldn't connect: %w", known)); got != error(known) {
		t.Errorf("got %v, want the wire.Error from the chain", got)
	}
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
