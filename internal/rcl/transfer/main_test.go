package transfer

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/queue"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/object"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/webdav"
)

// There can be only one runtime in a process, so all tests share it. Each has connections of
// its own.
var (
	runtime     *rcl.Runtime
	connections = store.NewMemory()
	scratch     string
	// environment is the one the tests were started with. Go needs it to build a program.
	environment = os.Environ()
	number      atomic.Int64
	// certificate is for the servers here with TLS. On macOS and Windows, Go asks the system what to trust, and not the
	// variable of this process.
	certificate tls.Certificate
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	var err error
	if scratch, err = os.MkdirTemp("", "filebridge-transfer-"); err != nil {
		panic(err)
	}
	defer os.RemoveAll(scratch)
	dir := func(name string) string {
		path := filepath.Join(scratch, name)
		if err := os.Mkdir(path, 0o700); err != nil {
			panic(err)
		}
		return path
	}
	home := dir("home")
	for _, name := range []string{"HOME", "USERPROFILE"} {
		if err := os.Setenv(name, home); err != nil {
			panic(err)
		}
	}
	trusted := httptest.NewTLSServer(nil)
	certificate = trusted.TLS.Certificates[0]
	trusted.Close()
	if err := os.WriteFile(filepath.Join(scratch, "certificate"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Certificate[0]}), 0o600); err != nil {
		panic(err)
	}
	if err := os.Setenv("SSL_CERT_FILE", filepath.Join(scratch, "certificate")); err != nil {
		panic(err)
	}
	// The first use of it changes it, also when a test server closes, while rclone may be copying it.
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
	runtime, err = rcl.Start(rcl.Config{
		ConfigDir: dir("config"), CacheDir: dir("cache"),
		Store: connections, Logger: slog.New(slog.DiscardHandler), Redactor: redact.New(),
	})
	if err != nil {
		panic(err)
	}
	lookAgainAfter, smallestPart = time.Millisecond, 1
	code := m.Run()
	stopS3()
	defer stopSMB()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := runtime.Close(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Close:", err)
		code = 1
	}
	return code
}

// target is a place to copy to and from, and a way to look at it past rclone.
type target struct {
	id string
	// root is the folder on the disk that holds the files of the target, or "".
	root  string
	read  func(path string) (string, bool)
	write func(path, content string)
}

func connect(t testing.TB, typ, root string, options map[string]string) string {
	t.Helper()
	id := fmt.Sprintf("c_%d", number.Add(1))
	if err := connections.Add(store.Connection{ID: id, Label: id, Type: typ, Root: root, Options: options}); err != nil {
		t.Fatal(err)
	}
	return id
}

// hasLabel gives a connection the name that a user sees.
func hasLabel(t testing.TB, id, label string) {
	t.Helper()
	if err := connections.Edit(id, nil, func(c *store.Connection) error { c.Label = label; return nil }); err != nil {
		t.Fatal(err)
	}
}

func onDisk(t testing.TB, id, root string) *target {
	return &target{id: id, root: root,
		read: func(path string) (string, bool) {
			t.Helper()
			content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("read %s: %v", path, err)
			}
			return string(content), err == nil
		},
		write: func(path, content string) {
			t.Helper()
			name := filepath.Join(root, filepath.FromSlash(path))
			err := os.MkdirAll(filepath.Dir(name), 0o700)
			if err == nil {
				err = os.WriteFile(name, []byte(content), 0o600)
			}
			if err != nil {
				t.Error(err)
			}
		},
	}
}

// localDisk is a folder of the local disk.
func localDisk(t testing.TB) *target {
	root := t.TempDir()
	return onDisk(t, connect(t, "local", root, nil), root)
}

// sftpServer keeps its files in memory.
func sftpServer(t testing.TB, config testssh.Config) (*target, *testssh.Server) {
	t.Helper()
	key := testssh.NewKey(t, ssh.KeyAlgoED25519)
	config.HostKeys = []ssh.Signer{key}
	server := testssh.Start(t, config)
	if err := connections.Trust(store.TrustedKey{
		Address: server.Addr(), Type: key.PublicKey().Type(),
		Key: base64.StdEncoding.EncodeToString(key.PublicKey().Marshal()),
	}); err != nil {
		t.Fatal(err)
	}
	options := server.Options()
	options["pass"] = obscure.MustObscure(options["pass"])
	id := connect(t, "sftp", "/", options)
	return &target{id: id,
		read:  func(path string) (string, bool) { return server.ReadFile("/" + path) },
		write: func(path, content string) { server.WriteFile("/"+path, content) },
	}, server
}

// webDAV serves a folder. before may answer a request instead of the server.
func webDAV(t testing.TB, before func(root string, w http.ResponseWriter, r *http.Request) bool) *target {
	t.Helper()
	return webDAVOn(t, t.TempDir(), before)
}

func webDAVOn(t testing.TB, root string, before func(root string, w http.ResponseWriter, r *http.Request) bool) *target {
	t.Helper()
	return webDAVIn(t, root, "", before)
}

// webDAVIn is a connection to a folder of the server. rclone looks at that when it opens the connection.
func webDAVIn(t testing.TB, root, folder string, before func(root string, w http.ResponseWriter, r *http.Request) bool) *target {
	t.Helper()
	handler := &webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if before == nil || !before(root, w, r) {
			handler.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return onDisk(t, connect(t, "webdav", folder, map[string]string{"url": server.URL, "vendor": "other"}), filepath.Join(root, folder))
}

// memory is rclone's object store without a marker for uploads.
func memory(t testing.TB) *target {
	t.Helper()
	id := connect(t, "memory", fmt.Sprintf("bucket-%d", number.Add(1)), nil)
	return throughRclone(t, id)
}

// The key for rclone's S3 server.
const (
	s3ID     = "test-id-1"
	s3Secret = "test-secret-1"
)

var s3Process struct {
	sync.Mutex
	command *exec.Cmd
	stop    io.Closer
	url     string
	root    string // each folder in it is a bucket
	err     error
}

// copyWithPause makes a copy of rclone whose S3 server rests when nobody asks it for anything. It has to look
// into its folders for every request, because the tests put files there past it. But with --dir-cache-time 0,
// rclone also cleans up its lists without a pause as soon as somebody has written a file, and takes more than
// one processor for that. In the copy it waits a second in between.
func copyWithPause(rclone, folder string) error {
	if err := os.CopyFS(folder, os.DirFS(rclone)); err != nil {
		return err
	}
	name := filepath.Join(folder, "vfs", "dir.go")
	source, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	const reset = "cleanupTimer.Reset("
	if !strings.Contains(string(source), reset) {
		return errors.New("rclone cleans up its lists in another way now")
	}
	return os.WriteFile(name, []byte(strings.ReplaceAll(string(source), reset, reset+"time.Second + ")), 0o600)
}

// startS3 starts rclone's own S3 server as another process. Its package cannot be imported,
// because it needs modules that filebridge does not have.
func startS3(t testing.TB) (address, root string) {
	t.Helper()
	p := &s3Process
	p.Lock()
	defer p.Unlock()
	if p.command == nil && p.err == nil {
		p.err = func() error {
			list := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/rclone/rclone")
			list.Env = environment
			rclone, err := list.Output()
			if err != nil {
				return fmt.Errorf("cannot find rclone: %w", err)
			}
			source, program := filepath.Join(scratch, "source"), filepath.Join(scratch, "rclone")
			if err := copyWithPause(strings.TrimSpace(string(rclone)), source); err != nil {
				return fmt.Errorf("cannot change rclone: %w", err)
			}
			// Without its folder, which has another name each time, Go finds in its cache what it has built before.
			build := exec.Command("go", "build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", program, ".")
			build.Dir, build.Env = source, environment
			begin := time.Now()
			if out, err := build.CombinedOutput(); err != nil {
				return fmt.Errorf("cannot build rclone: %w\n%s", err, out)
			}
			t.Logf("rclone was built in %v", time.Since(begin))
			p.root = filepath.Join(scratch, "s3")
			if err := os.Mkdir(p.root, 0o700); err != nil {
				return err
			}
			// The shell ends the server when the tests are gone, whatever has ended them.
			serve := exec.Command("sh", "-c", `"$@" & read -r _; kill $!; wait`, "sh",
				program, "serve", "s3", "--addr", "127.0.0.1:0", "--auth-key", s3ID+","+s3Secret,
				"--vfs-cache-mode", "off", "--dir-cache-time", "0", p.root)
			serve.Env = []string{"HOME=" + filepath.Join(scratch, "home"), "RCLONE_CONFIG=" + os.DevNull}
			output, err := serve.StderrPipe()
			if err != nil {
				return err
			}
			if p.stop, err = serve.StdinPipe(); err != nil {
				return err
			}
			if err := serve.Start(); err != nil {
				return err
			}
			p.command = serve
			lines, said := bufio.NewReader(output), ""
			for {
				line, err := lines.ReadString('\n')
				said += line
				if err != nil {
					return fmt.Errorf("the S3 server has not started: %w\n%s", err, said)
				}
				if found := regexp.MustCompile(`http://127\.0\.0\.1:\d+`).FindString(line); found != "" {
					p.url = found
					go func() { _, _ = io.Copy(io.Discard, lines) }() // ends with the process
					return nil
				}
			}
		}()
	}
	if p.err != nil {
		t.Fatal(p.err)
	}
	return p.url, p.root
}

func stopS3() {
	if p := &s3Process; p.command != nil {
		_ = p.stop.Close()
		_ = p.command.Wait()
	}
}

// s3 is a bucket. before sees the requests first, and may answer them itself.
func s3Bucket(t testing.TB, options map[string]string, before func(root string, next http.Handler, w http.ResponseWriter, r *http.Request)) *target {
	t.Helper()
	address, buckets := startS3(t)
	bucket := fmt.Sprintf("bucket-%d", number.Add(1))
	root := filepath.Join(buckets, bucket)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		to, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		next := &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.SetURL(to)
				r.Out.Host = r.In.Host // it is a part of the signature
			},
			ErrorLog: slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			before(root, next, w, r)
		}))
		t.Cleanup(server.Close)
		address = server.URL
	}
	all := map[string]string{
		"provider": "Rclone", "endpoint": address, "access_key_id": s3ID, "secret_access_key": s3Secret,
	}
	maps.Copy(all, options)
	return onDisk(t, connect(t, "s3", bucket, all), root)
}

// objectStore is a bucket on the server of s3test, which keeps versions if a test says so. options are more of the
// connection.
func objectStore(t testing.TB, options map[string]string) (*target, *s3test.Server) {
	t.Helper()
	server := s3test.Start(t)
	all := server.Options()
	maps.Copy(all, options)
	return &target{id: connect(t, "s3", s3test.Bucket, all),
		read:  func(path string) (string, bool) { content, found := server.Objects()[path]; return content, found },
		write: func(path, content string) { server.Put(path, content) },
	}, server
}

// throughRclone looks at a target with the backend itself, for those that have no other way.
func throughRclone(t testing.TB, id string) *target {
	use := func(fn func(ctx context.Context, f fs.Fs) error) {
		t.Helper()
		if err := runtime.Use(context.Background(), []string{id}, func(ctx context.Context, b []*rcl.Backend) error {
			return fn(ctx, b[0].Fs)
		}); err != nil {
			t.Error(err)
		}
	}
	return &target{id: id,
		read: func(path string) (content string, found bool) {
			t.Helper()
			use(func(ctx context.Context, f fs.Fs) error {
				o, err := f.NewObject(ctx, path)
				if errors.Is(err, fs.ErrorObjectNotFound) {
					return nil
				}
				if err != nil {
					return err
				}
				in, err := o.Open(ctx)
				if err != nil {
					return err
				}
				defer in.Close()
				all, err := io.ReadAll(in)
				content, found = string(all), true
				return err
			})
			return content, found
		},
		write: func(path, content string) {
			t.Helper()
			use(func(ctx context.Context, f fs.Fs) error {
				info := object.NewStaticObjectInfo(path, time.Now(), int64(len(content)), true, nil, nil)
				_, err := f.Put(ctx, strings.NewReader(content), info)
				return err
			})
		},
	}
}

func (g *target) at(path string) wire.Location { return wire.Location{Connection: g.id, Path: path} }

// newUpload describes the copy of a file as the queue would.
func newUpload(t testing.TB, files *Files, from, to wire.Location) queue.Upload {
	t.Helper()
	seen, err := files.Stat(t.Context(), from)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	return queue.Upload{Item: fmt.Sprintf("i%d", number.Add(1)), Source: from, Target: to, Seen: seen}
}

func ignore(queue.Progress) {}

// copyTo copies a file completely.
func copyTo(t testing.TB, files *Files, from, to wire.Location) queue.Receipt {
	t.Helper()
	u := newUpload(t, files, from, to)
	r, err := files.Upload(t.Context(), u, ignore)
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if err := files.Commit(t.Context(), u, r); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	return r
}

func wantCode(t testing.TB, err error, code wire.Code) {
	t.Helper()
	var known *wire.Error
	if !errors.As(err, &known) || known.Code != code {
		t.Fatalf("got error %v, want code %s", err, code)
	}
}

// wantExists fails unless err is ErrExists itself.
func wantExists(t testing.TB, err error) {
	t.Helper()
	if err != queue.ErrExists {
		t.Fatalf("got error %v, want ErrExists", err)
	}
}

// wantFile fails unless the target has the file with the content.
func (g *target) wantFile(t testing.TB, path, content string) {
	t.Helper()
	got, ok := g.read(path)
	if !ok {
		t.Errorf("%s does not exist", path)
	} else if got != content {
		t.Errorf("%s has %d other bytes, want %d", path, len(got), len(content))
	}
}

func (g *target) wantNone(t testing.TB, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if got, ok := g.read(path); ok {
			t.Errorf("%s exists, with %d bytes", path, len(got))
		}
	}
}

func eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting: %s", what)
		}
	}
}

// givesAllBack waits until no name, move or upload is reserved. A call for which nobody waited any more gives its own back a moment after its request
// has ended.
func givesAllBack(t testing.TB, files *Files) {
	t.Helper()
	eventually(t, "names, moves or uploads are remembered", func() bool {
		files.mu.Lock()
		defer files.mu.Unlock()
		return len(files.items) == 0
	})
}

// awaits is eventually for a channel that somebody closes.
func awaits(t testing.TB, what string, done <-chan struct{}) {
	t.Helper()
	eventually(t, what, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
}
