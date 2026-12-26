package transfer

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"

	"github.com/rclone/rclone/fs/fshttp"
)

// With TLS 1.3, a server sends something on the connection for a file, too. The end of an upload must not take from the server what
// it has not read yet.
func TestUploadToFTPWithTLS(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("Go asks the system here which certificates it trusts")
	}
	t.Parallel()
	source, files := localDisk(t), New(runtime)
	for name, version := range map[string]uint16{"TLS 1.2": tls.VersionTLS12, "TLS 1.3": tls.VersionTLS13} {
		to := ftpServer(t, ftpConfig{tls: &tls.Config{
			Certificates: []tls.Certificate{certificate}, MaxVersion: version,
			ClientAuth: tls.RequestClientCert, // then Go sends the tickets as late as OpenSSL
		}})
		for kind, size := range map[string]int{"empty": 0, "small": 3000, "large": 1 << 20} {
			t.Run(name+", "+kind, func(t *testing.T) {
				t.Parallel()
				content := text(size)
				source.write(name+kind, content)
				u := newUpload(t, files, source.at(name+kind), to.at(kind))
				r, err := files.Upload(t.Context(), u, func(queue.Progress) {})
				if err == nil {
					err = files.Commit(t.Context(), u, r)
				}
				if err != nil {
					t.Fatal(err)
				}
				to.wantFile(t, kind, content)
			})
		}
	}
}

// A server that never closes the connection does not hold an upload that somebody stops.
func TestServerDoesNotEndAnUpload(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	got, over := make(chan string, 1), make(chan struct{})
	defer close(over)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		all, _ := io.ReadAll(tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{certificate}}))
		_, _ = io.Copy(io.Discard, conn) // until the client closes its half of the connection below TLS too
		got <- string(all)
		<-over
		_ = conn.Close()
	}()
	conn, err := fshttp.NewDialer(t.Context()).Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	client := tls.Client(conn, &tls.Config{InsecureSkipVerify: true})
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		_, err := io.Copy(client, untilClosed{ctx, strings.NewReader("a file")})
		ended <- err
	}()
	select {
	case all := <-got:
		if all != "a file" {
			t.Errorf("the server has got %q", all)
		}
	case err := <-ended:
		t.Fatalf("the upload has ended without a word to the server: %v", err)
	}
	select {
	case err := <-ended:
		t.Fatalf("the upload has ended before the connection: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}
