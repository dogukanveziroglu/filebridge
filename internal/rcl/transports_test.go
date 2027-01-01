package rcl

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/fshttp"
)

// sourceOf returns the Go files of a folder that are no tests, by their path below it.
func sourceOf(t *testing.T, folder string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(folder, func(at string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(at, ".go") || strings.HasSuffix(at, "_test.go") {
			return err
		}
		content, err := os.ReadFile(at)
		below, _ := filepath.Rel(folder, at)
		files[filepath.ToSlash(below)] = string(content)
		return err
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("%s: %d files, %v", folder, len(files), err)
	}
	return files
}

// A provider that shares the transport and is not in sharesTransport would get that of another connection with its accepted certificate, or
// give its own to one. A new version of rclone can bring one.
func TestWhoSharesTheTransport(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/rclone/rclone").Output()
	if err != nil {
		t.Fatal(err)
	}
	var folders []string
	for name, text := range sourceOf(t, filepath.Join(strings.TrimSpace(string(out)), "backend")) {
		if folder, _, _ := strings.Cut(name, "/"); strings.Contains(text, "fshttp.NewTransport(") || strings.Contains(text, "azureblob/auth\"") {
			folders = append(folders, folder)
		}
	}
	slices.Sort(folders)
	if folders = slices.Compact(folders); !slices.Equal(folders, sharesTransport) {
		t.Errorf("rclone has %v, and sharesTransport %v", folders, sharesTransport)
	}
}

// Only replaceCheck switches the check of the TLS library off, and it puts another one in its place.
func TestOnePlaceReplacesTheCheck(t *testing.T) {
	const field = "InsecureSkipVerify"
	places := map[string]int{"internal/rcl/transports.go": 1, "internal/rcl/rcl.go": 1} // the second one says false
	for name, text := range sourceOf(t, filepath.Join("..", "..", "internal")) {
		name = "internal/" + name
		if found := strings.Count(text, field); found != places[name] {
			t.Errorf("%s has %q %d times", name, field, found)
		}
		// Only what is below this package can give rclone an option.
		if strings.HasPrefix(name, "internal/rcl/") && !isOnlyInComments(text, "no_check_certificate") {
			t.Errorf("%s has an option of rclone that switches the check off", name)
		}
	}
	for name, text := range sourceOf(t, filepath.Join("..", "..", "cmd")) {
		if strings.Contains(text, field) {
			t.Errorf("cmd/%s has %q", name, field)
		}
	}
}

func isOnlyInComments(text, word string) bool {
	for line := range strings.Lines(text) {
		if code, _, _ := strings.Cut(line, "//"); strings.Contains(code, word) {
			return false
		}
	}
	return true
}

// A server that takes a connection and says nothing holds up nobody else, although all of these backends take their transport from one
// place.
func TestSilentServerHoldsUpNoOtherTransport(t *testing.T) {
	silent := listen(t) // before the runtime, so that it answers until that is closed
	r, s := testRuntime(t, nil)
	reached, isOver := make(chan struct{}, 100), make(chan struct{})
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			reached <- struct{}{}
			go func() {
				<-isOver
				_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n") // after which nobody tries again
				_ = c.Close()
			}()
		}
	}()
	t.Cleanup(func() { close(isOver) })
	host, port, _ := net.SplitHostPort(silent.Addr().String())
	key := base64.StdEncoding.EncodeToString([]byte(secretOfTests))
	server, options := startFTP(t, testtls.Certificate(t, nil, nil), true)
	works := tlsKind{typ: "ftp"}.connect(s, "c_works", options)
	sayYes(t, r, wantQuestion(t, list(r, works), server.shown))
	for typ, options := range map[string]map[string]string{
		"ftp":        {"host": host, "port": port, "user": "me", "pass": obscure.MustObscure(secretOfTests), "explicit_tls": "true"},
		"swift":      {"auth": "https://" + silent.Addr().String() + "/auth/v1.0", "user": "me", "key": secretOfTests, "auth_version": "1"},
		"azureblob":  {"account": "me", "key": key, "endpoint": "http://" + silent.Addr().String()},
		"azurefiles": {"account": "me", "key": key, "share_name": "x", "endpoint": "http://" + silent.Addr().String()},
	} {
		t.Run(typ, func(t *testing.T) {
			id := tlsKind{typ: typ, root: "folder/below"}.connect(s, "c_"+typ, options)
			go func() { _ = list(r, id) }()
			<-reached
			r.Invalidate(works)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if _, err := r.List(ctx, works, ""); err != nil {
				t.Error(err)
			}
		})
	}
}

// Many connections that take their transport at the same time never get that of another one.
func TestEveryTurnHasItsOwnTransport(t *testing.T) {
	testRuntime(t, nil)
	strict := fshttp.NewTransport(t.Context())
	var mu sync.Mutex
	all := map[*fshttp.Transport]int{strict: -1}
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() {
			errOfOpening := errors.New("as if there were no server")
			var changed *http.Transport
			err := withOwnTransport(t.Context(), func(h *http.Transport) { changed = h }, func(ctx context.Context) error {
				own := fshttp.NewTransport(ctx)
				if i%2 == 0 {
					_ = ctx.Err() // as every backend asks before it connects; without that, the turn ends with the opening
				}
				mu.Lock()
				defer mu.Unlock()
				if other, isThere := all[own]; isThere {
					t.Errorf("%d has the transport of %d", i, other)
				}
				all[own] = i
				return errOfOpening
			})
			mu.Lock()
			defer mu.Unlock()
			if err != errOfOpening || changed == nil {
				t.Errorf("%v, %v", err, changed)
			}
			for own, of := range all {
				if of == i && own.Transport != changed {
					t.Errorf("%d: another transport was changed", i)
				}
			}
		})
	}
	wg.Wait()
	after := fshttp.NewTransport(t.Context())
	if _, isThere := all[after]; isThere || after.TLSClientConfig.InsecureSkipVerify {
		t.Error("whoever comes without a turn gets the transport of a connection")
	}
	// One that has failed before it took a transport changes none.
	err := withOwnTransport(t.Context(), func(*http.Transport) { t.Error("a transport was changed") }, func(context.Context) error { return errStopping })
	if wire.CodeOf(err) != wire.CodeEngineStopping {
		t.Error(err)
	}
}

// The transport of FTP is only its configuration, so an accepted certificate is part of that, and of nothing else.
func TestStrictConfigurationStaysStrict(t *testing.T) {
	r, s := testRuntime(t, nil)
	server, options := startFTP(t, testtls.Certificate(t, nil, nil), true)
	id := tlsKind{typ: "ftp"}.connect(s, "c_1", options)
	sayYes(t, r, wantQuestion(t, list(r, id), server.shown))
	if err := list(r, id); err != nil {
		t.Fatal(err)
	}
	for name, config := range map[string]*tls.Config{
		"the shared one": fshttp.NewTransport(t.Context()).TLSClientConfig, "the default one": http.DefaultTransport.(*http.Transport).TLSClientConfig,
	} {
		if config != nil && (config.InsecureSkipVerify || config.VerifyConnection != nil) {
			t.Errorf("%s: %+v", name, config)
		}
	}
	if http.DefaultTransport.(*http.Transport).DialTLSContext != nil {
		t.Error("every client of this process would take the certificate")
	}
}

// A transport with an accepted certificate is like all others: it speaks HTTP/2, unless somebody has switched that off, and gives up a server
// that does not go on with TLS.
func TestTransportWithAnAcceptedCertificate(t *testing.T) {
	testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.TLS, server.EnableHTTP2 = &tls.Config{Certificates: []tls.Certificate{*shown}}, true
	server.StartTLS()
	defer server.Close()
	silent := listen(t)
	accepts := accepts{certificates: []store.Certificate{{Address: hostOf(server), Content: shown.Certificate[0]}, {Address: silent.Addr().String(), Content: shown.Certificate[0]}}}
	for name, major := range map[string]int{"HTTP/2": 2, "without it": 1} {
		client := http.Client{Transport: fshttp.NewTransportCustom(t.Context(), func(h *http.Transport) {
			if major == 1 {
				h.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
			}
		})}
		h := transportIn(client.Transport)
		accepts.put(h)
		resp, err := client.Get(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.ProtoMajor != major || resp.TLS == nil {
			t.Errorf("%s: %s", name, resp.Proto)
		}
		h.TLSHandshakeTimeout = 50 * time.Millisecond
		if _, err := client.Get("https://" + silent.Addr().String()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// countedConn counts the connections that are open.
type countedConn struct {
	net.Conn
	open *atomic.Int32
	once *sync.Once
}

func (c countedConn) Close() error {
	c.once.Do(func() { c.open.Add(-1) })
	return c.Conn.Close()
}

// The library does not close a connection after it has refused a certificate. Each try would leave one behind.
func TestRefusedConnectionIsClosed(t *testing.T) {
	testRuntime(t, nil)
	server := testtls.NewFront(t, testtls.Certificate(t, nil, nil), startPage(t))
	accepts := accepts{certificates: []store.Certificate{{Address: server.Address(), Content: []byte("another one")}}}
	var open atomic.Int32
	client := http.Client{Transport: fshttp.NewTransportCustom(t.Context(), func(h *http.Transport) {
		dial := h.DialContext
		h.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			open.Add(1)
			return countedConn{c, &open, &sync.Once{}}, nil
		}
		accepts.put(h)
	})}
	for range 3 {
		if _, err := client.Get("https://" + server.Address() + "/"); !errors.As(err, new(*tls.CertificateVerificationError)) {
			t.Fatal(err)
		}
	}
	if n := open.Load(); n != 0 {
		t.Errorf("%d connections are still open", n)
	}
}

// Over a proxy of the environment, the library connects by itself and does not say where to. So an accepted certificate does not count there, also
// if the engine was started without the proxy when the user has said yes.
func TestAcceptedCertificateOverAProxy(t *testing.T) {
	testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	server := testtls.NewFront(t, shown, startPage(t))
	proxy := listen(t)
	go func() {
		for {
			c, err := proxy.Accept()
			if err != nil {
				return
			}
			go connectProxy(c, "")
		}
	}()
	secure := testtls.NewFront(t, testtls.Certificate(t, known, nil), proxy.Addr().String())
	accepts := accepts{certificates: []store.Certificate{{Address: server.Address(), Content: shown.Certificate[0]}}}
	for name, address := range map[string]string{"none": "", "over HTTP": "http://" + proxy.Addr().String(), "over HTTPS": "https://" + secure.Address()} {
		client := http.Client{Transport: fshttp.NewTransportCustom(t.Context(), func(h *http.Transport) {
			h.Proxy = nil
			if address != "" {
				u, err := url.Parse(address)
				if err != nil {
					t.Fatal(err)
				}
				h.Proxy = http.ProxyURL(u)
			}
			accepts.put(h)
		})}
		resp, err := client.Get("https://" + server.Address() + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
		if got := server.Received(); address == "" && (err != nil || got == "") || address != "" && (!errors.As(err, new(*tls.CertificateVerificationError)) || got != "") {
			t.Errorf("%s: %v; the server has got %q", name, err, got)
		}
	}
}

// Over FTP, each list goes on with the session of the commands. The check runs for it too, and sees the certificate of the beginning.
func TestCheckRunsForOlderSessions(t *testing.T) {
	testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	server := testtls.NewFront(t, shown, startDAV(t))
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		config := &tls.Config{ServerName: "127.0.0.1", ClientSessionCache: tls.NewLRUClientSessionCache(1), MaxVersion: version}
		accepted := store.Certificate{Content: shown.Certificate[0]}
		connect := func() (resumed bool, err error) {
			conn, err := tls.Dial("tcp", server.Address(), config)
			if err != nil {
				return false, err
			}
			defer func() { _ = conn.Close() }()
			// The ticket for the next one comes with the first answer.
			if _, err := io.WriteString(conn, "GET / HTTP/1.0\r\n\r\n"); err == nil {
				_, err = io.ReadAll(conn)
			}
			return conn.ConnectionState().DidResume, err
		}
		accept(config, "127.0.0.1", accepted)
		if resumed, err := connect(); err != nil || resumed {
			t.Fatalf("the first one: %t, %v", resumed, err)
		}
		if resumed, err := connect(); err != nil || !resumed {
			t.Fatalf("the second one: %t, %v", resumed, err)
		}
		accept(config, "127.0.0.1", store.Certificate{Content: []byte("another one")})
		server.Received()
		if _, err := connect(); !errors.As(err, new(*tls.CertificateVerificationError)) {
			t.Errorf("an older session with a certificate that does not count: %v", err)
		}
		if got := server.Received(); got != "" {
			t.Errorf("the server has got %q", got)
		}
	}
}
