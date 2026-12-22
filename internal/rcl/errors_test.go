package rcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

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
		{"sftp request not sent", fmt.Errorf("failed to send packet: %w", io.EOF), wire.CodeRemoteUnreachable},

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

	if err := mapError(nil); err != nil {
		t.Errorf("mapError(nil) = %#v", err)
	}
	known := wire.Errorf(wire.CodeTrustRequired, "trust me")
	if got := mapError(fmt.Errorf("couldn't connect: %w", known)); got != error(known) {
		t.Errorf("got %v, want the wire.Error from the chain", got)
	}
}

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
