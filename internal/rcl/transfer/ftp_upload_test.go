package transfer

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/fshttp"
)

// lateTickets is for a server that sends its tickets as late as one with OpenSSL.
func lateTickets(version uint16) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{certificate}, MaxVersion: version, ClientAuth: tls.RequestClientCert}
}

// With TLS 1.3, a server sends something on the connection for a file, too. The end of an upload must not take from the server what
// it has not read yet.
func TestUploadToFTPWithTLS(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("Go asks the system here which certificates it trusts")
	}
	t.Parallel()
	source, files := localDisk(t), New(runtime)
	for name, version := range map[string]uint16{"TLS 1.2": tls.VersionTLS12, "TLS 1.3": tls.VersionTLS13} {
		to := ftpServer(t, ftpConfig{tls: lateTickets(version)})
		t.Run(name+", marker", func(t *testing.T) {
			t.Parallel()
			if err := files.Mark(t.Context(), queue.Upload{Item: "marker", Target: to.at("fb-marker.partial")}); err != nil {
				t.Fatal(err)
			}
			to.wantFile(t, "fb-marker.partial", markText)
		})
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

// To delete a copy that the server does not show, the engine makes it anew first. That is an upload too.
func TestDiscardHiddenOnFTPWithTLS(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("Go asks the system here which certificates it trusts")
	}
	t.Parallel()
	source, files := localDisk(t), New(runtime)
	source.write(".htaccess", "new")
	to := ftpServer(t, ftpConfig{tls: lateTickets(tls.VersionTLS13), hidesDots: true, keepsWhole: true})
	u := newUpload(t, files, source.at(".htaccess"), to.at(".htaccess"))
	if _, err := files.Upload(t.Context(), u, ignore); err == nil {
		t.Fatal("the server does not show the copy")
	}
	if err := files.Discard(t.Context(), u); err != nil {
		t.Error(err)
	}
	if left := namesIn(to.root); len(left) != 0 {
		t.Errorf("%v is still there", left)
	}
}

// The user can give a slow server more time, and the end of an upload must not take it back.
func TestSlowServerEndsAnUpload(t *testing.T) {
	t.Parallel()
	plain := ftpServer(t, ftpConfig{})
	connection, err := connections.Connection(plain.id)
	if err != nil {
		t.Fatal(err)
	}
	const endless = 365 * 24 * time.Hour
	for option, want := range map[string]time.Duration{
		"": time.Minute, "10s": time.Minute, "5m": 5 * time.Minute, "off": endless, "0s": endless,
	} {
		options := maps.Clone(connection.Options)
		if option != "" {
			options["shut_timeout"] = option
		}
		if err := runtime.Use(t.Context(), []string{connect(t, "ftp", "", options)}, func(ctx context.Context, b []*rcl.Backend) error {
			if got := toFTP(b[0].Fs).(ftpTarget).untilClosed(ctx, nil).limit; got != want {
				t.Errorf("%q: the server has %v, want %v", option, got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for limit, isEnough := range map[time.Duration]bool{time.Minute: false, 5 * time.Minute: true, endless: true} {
		synctest.Test(t, func(t *testing.T) {
			ours, theirs := net.Pipe()
			// The limit for a copy that does not get on is shorter than the time that the server needs.
			const usual = 90 * time.Second
			ctx, cancel := rcl.WithLimit(t.Context(), usual)
			defer cancel()
			read := make(chan error, 1)
			go func() {
				server := tls.Server(theirs, &tls.Config{Certificates: []tls.Certificate{certificate}})
				all, err := io.ReadAll(server)
				if err == nil && string(all) != "a file" {
					err = fmt.Errorf("the server has got %q", all)
				}
				time.Sleep(2 * time.Minute) // for the disk
				read <- errors.Join(err, server.Close())
			}()
			begin := time.Now()
			client := tls.Client(impatient{ours, 30 * time.Second}, &tls.Config{InsecureSkipVerify: true})
			if _, err := io.Copy(client, untilClosed{ctx, strings.NewReader("a file"), limit}); err != nil {
				t.Error(err)
			}
			if took := time.Since(begin); took != min(limit, 2*time.Minute) {
				t.Errorf("%v: the upload has ended after %v", limit, took)
			}
			if err := <-read; (err == nil) != isEnough {
				t.Errorf("%v: the server says %v", limit, err)
			}
			_ = ours.Close()
			// The server has not said anything, so nothing has started the limit of the copy again. Others who wait for it would hear that
			// it answers.
			if <-ctx.Done(); time.Since(begin) != limit+usual {
				t.Errorf("%v: the limit of the copy has ended after %v", limit, time.Since(begin))
			}
		})
	}
}

// impatient is a connection that gives up after some time without data, as those of rclone do.
type impatient struct {
	net.Conn
	limit time.Duration
}

func (c impatient) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == nil && n > 0 {
		err = c.SetDeadline(time.Now().Add(c.limit))
	}
	return n, err
}

func (c impatient) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if err == nil && n > 0 {
		err = c.SetDeadline(time.Now().Add(c.limit))
	}
	return n, err
}

// A server that never closes the connection does not hold an upload that somebody stops. That nothing else ends it is in the test
// above.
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
		_, err := io.Copy(client, untilClosed{ctx, strings.NewReader("a file"), time.Minute})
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
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if err := conn.SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("the connection is still open: %v", err)
	}
}

// The server goes while a copy is read back, and over FTP that looks like the end of the file. The copy is not damaged: it stays, and is good when the server
// is there again.
func TestServerGoesWhileACopyIsReadBack(t *testing.T) {
	t.Parallel()
	for name, encrypted := range map[string]*tls.Config{"plain": nil, "encrypted": lateTickets(tls.VersionTLS13)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var to *target
			var cuts atomic.Int32
			at := func(argument string) string { return filepath.Join(to.root, path.Base(argument)) }
			config := ftpConfig{tls: encrypted}
			config.within = func(command, argument string) {
				if command == "RETR" && cuts.CompareAndSwap(0, 1) {
					if err := os.Truncate(at(argument), 2); err != nil { // all that comes until the server goes
						t.Error(err)
					}
				}
			}
			config.after = func(command, argument string) bool {
				if command != "RETR" || !cuts.CompareAndSwap(1, 2) {
					return false
				}
				if err := os.WriteFile(at(argument), []byte("small"), 0o600); err != nil {
					t.Error(err)
				}
				return true
			}
			to = ftpServer(t, config)
			source := localDisk(t)
			source.write("a", "small")
			files := New(runtime)
			u := newUpload(t, files, source.at("a"), to.at("a"))
			_, err := files.Upload(t.Context(), u, ignore)
			if code := wire.CodeOf(err); code != wire.CodeRemoteUnreachable || errors.Is(err, errDiffers) {
				t.Errorf("while the server goes: %v", err)
			}
			if there, err := filepath.Glob(filepath.Join(to.root, "fb-*.partial")); err != nil || cuts.Load() != 2 || len(there) != 1 {
				t.Errorf("after that, the server has %q, %v, cut %d", there, err, cuts.Load())
			}
			receipt, err := files.Upload(t.Context(), u, ignore)
			if err == nil {
				err = files.Commit(t.Context(), u, receipt)
			}
			if err != nil {
				t.Errorf("when it is there again: %v", err)
			}
			to.wantFile(t, "a", "small")
		})
	}
}
