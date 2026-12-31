package rcl

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/certificate"
	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/testssh"
	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/object"
	"golang.org/x/net/webdav"
)

// The first authority is the one that this computer trusts: Go takes its file in place of what the system has, on Windows and on a Mac too.
var known, unknown *testtls.Authority

func TestMain(m *testing.M) { os.Exit(withAuthorities(m)) }

func withAuthorities(m *testing.M) int {
	known, unknown = testtls.NewAuthority("An authority that everybody knows"), testtls.NewAuthority("Home of somebody")
	folder, err := os.MkdirTemp("", "filebridge-rcl-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(folder) }()
	file := filepath.Join(folder, "authority")
	if err := os.WriteFile(file, known.PEM(), 0o600); err != nil {
		panic(err)
	}
	if err := os.Setenv("SSL_CERT_FILE", file); err != nil {
		panic(err)
	}
	return m.Run()
}

// tlsKind is a kind of connection that can meet a certificate that this computer does not trust.
type tlsKind struct {
	name, typ string
	// start starts a server that shows a certificate, and returns the options for it.
	start func(t *testing.T, shown *tls.Certificate) (tlsTarget, map[string]string)
	root  string
}

// tlsTarget is such a server.
type tlsTarget interface {
	Show(*tls.Certificate)
	Cut()
	Received() string // in plain, without what belongs to the beginning of TLS
	Address() string
}

const secretOfTests = "tls-pass-1"

func overHTTP(options func(address string) map[string]string, start func(t *testing.T) string) func(*testing.T, *tls.Certificate) (tlsTarget, map[string]string) {
	return func(t *testing.T, shown *tls.Certificate) (tlsTarget, map[string]string) {
		f := testtls.NewFront(t, shown, start(t))
		return f, options("https://" + f.Address())
	}
}

var tlsKinds = []tlsKind{
	{name: "WebDAV", typ: "webdav", start: overHTTP(davOptions, startDAV)},
	{name: "WebDAV with a root", typ: "webdav", root: "docs", start: overHTTP(davOptions, startDAV)},
	{name: "a web page", typ: "http", start: overHTTP(func(address string) map[string]string { return map[string]string{"url": address} }, startPage)},
	{name: "a web page with a root", typ: "http", root: "docs", start: overHTTP(func(address string) map[string]string { return map[string]string{"url": address} }, startPage)},
	{name: "S3", typ: "s3", root: s3test.Bucket, start: overHTTP(s3Options, startStore)},
	{name: "S3 with a root", typ: "s3", root: s3test.Bucket + "/docs", start: overHTTP(s3Options, startStore)},
	{name: "Swift", typ: "swift", start: startSwift},
	{name: "FTP, explicit TLS", typ: "ftp", start: func(t *testing.T, shown *tls.Certificate) (tlsTarget, map[string]string) {
		return startFTP(t, shown, true)
	}},
	{name: "FTP, implicit TLS", typ: "ftp", start: func(t *testing.T, shown *tls.Certificate) (tlsTarget, map[string]string) {
		return startFTP(t, shown, false)
	}},
}

func davOptions(address string) map[string]string {
	return map[string]string{"url": address, "vendor": "other", "user": "me", "pass": obscure.MustObscure(secretOfTests)}
}

func s3Options(address string) map[string]string {
	return map[string]string{"provider": "Other", "endpoint": address, "access_key_id": "me", "secret_access_key": secretOfTests, "region": "x"}
}

func hostOf(server *httptest.Server) string { return server.Listener.Addr().String() }

func startDAV(t *testing.T) string {
	files := webdav.NewMemFS()
	_ = files.Mkdir(context.Background(), "/docs", 0o700)
	handler := &webdav.Handler{FileSystem: files, LockSystem: webdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); password != secretOfTests {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return hostOf(server)
}

func startPage(t *testing.T) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") {
			_, _ = io.WriteString(w, `<a href="a.txt">a.txt</a>`)
		} else if path.Ext(r.URL.Path) == "" {
			http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
		}
	}))
	t.Cleanup(server.Close)
	return hostOf(server)
}

func startStore(t *testing.T) string {
	server := s3test.Start(t)
	server.Put("docs/a.txt", "a")
	return strings.TrimPrefix(server.Options()["endpoint"], "http://")
}

// startSwift starts the two servers of Swift behind one address.
func startSwift(t *testing.T, shown *tls.Certificate) (tlsTarget, map[string]string) {
	storage := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/auth/v1.0":
			w.Header().Set("X-Storage-Url", storage)
			w.Header().Set("X-Auth-Token", "token-1")
		case r.URL.Query().Get("marker") != "":
			_, _ = io.WriteString(w, "[]")
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"name":"one","count":1,"bytes":1}]`)
		}
	}))
	t.Cleanup(server.Close)
	f := testtls.NewFront(t, shown, hostOf(server))
	storage = "https://" + f.Address() + "/v1/AUTH_me"
	return f, map[string]string{"auth": "https://" + f.Address() + "/auth/v1.0", "user": "me", "key": secretOfTests, "auth_version": "1"}
}

// ftpWithTLS is an FTP server. The connections for lists and files can show another certificate than the one for the commands.
type ftpWithTLS struct {
	listener   net.Listener
	isExplicit bool

	mu           sync.Mutex
	shown, onFTP *tls.Certificate // onFTP is for the lists, if it is not nil
	conns        []net.Conn
	seen         int
	lists        int    // that have gone on with an older session
	refusal      string // what it says in place of a list
	isOld        bool   // it ends a connection that offers TLS 1.3, as some servers with a fault do
	got          bytes.Buffer
}

func startFTP(t *testing.T, shown *tls.Certificate, isExplicit bool) (*ftpWithTLS, map[string]string) {
	t.Helper()
	s := &ftpWithTLS{listener: listen(t), shown: shown, isExplicit: isExplicit}
	go func() {
		for {
			c, err := s.listener.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.seen, s.conns = s.seen+1, append(s.conns, c)
			s.mu.Unlock()
			go s.serve(c)
		}
	}()
	t.Cleanup(s.Cut)
	host, port, _ := net.SplitHostPort(s.Address())
	options := map[string]string{"host": host, "port": port, "user": "me", "pass": obscure.MustObscure(secretOfTests)}
	if options["tls"] = "true"; isExplicit {
		delete(options, "tls")
		options["explicit_tls"] = "true"
	}
	return s, options
}

func (s *ftpWithTLS) Address() string { return s.listener.Addr().String() }

func (s *ftpWithTLS) Show(c *tls.Certificate) {
	s.mu.Lock()
	s.shown = c
	s.mu.Unlock()
	s.Cut()
}

func (s *ftpWithTLS) Cut() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
}

func (s *ftpWithTLS) Received() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := s.got.String()
	s.got.Reset()
	return text
}

func (s *ftpWithTLS) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	data, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	defer testssh.CloseForGood(data)
	config := &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.shown, nil
	}, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.isOld && slices.Contains(hello.SupportedVersions, tls.VersionTLS13) {
			return nil, errStopping
		}
		return nil, nil // the one of above
	}}
	isSecure := !s.isExplicit
	if isSecure {
		c = tls.Server(c, config)
	}
	lines := bufio.NewScanner(c)
	say := func(format string, args ...any) { fmt.Fprintf(c, format+"\r\n", args...) }
	say("220 ready")
	for lines.Scan() {
		command, _, _ := strings.Cut(lines.Text(), " ")
		if command != "AUTH" {
			s.mu.Lock()
			s.got.WriteString(lines.Text() + "\n")
			s.mu.Unlock()
		}
		switch command {
		case "AUTH":
			say("234 go on")
			c, isSecure = tls.Server(c, config), true
			lines = bufio.NewScanner(c)
		case "USER":
			say("331 password")
		case "PASS":
			say("230 logged in")
		case "TYPE", "OPTS", "NOOP", "PBSZ", "PROT":
			say("200 ok")
		case "CWD":
			say("250 ok")
		case "PWD":
			say(`257 "/" is where you are`)
		case "EPSV":
			say("229 (|||%d|)", data.Addr().(*net.TCPAddr).Port)
		case "LIST":
			list, err := data.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			other, refusal := s.onFTP, s.refusal
			s.mu.Unlock()
			if refusal != "" {
				_ = list.Close()
				say("%s", refusal)
				continue
			}
			say("150 here it comes")
			secure := tls.Server(list, config)
			if other != nil { // somebody else, who knows nothing of the session
				secure = tls.Server(list, &tls.Config{Certificates: []tls.Certificate{*other}})
			}
			_, _ = io.WriteString(secure, "-rw-r--r-- 1 me me 5 Jan 01 2020 a.txt\r\n")
			_ = secure.Close()
			if secure.ConnectionState().DidResume {
				s.mu.Lock()
				s.lists++
				s.mu.Unlock()
			}
			say("226 done")
		default:
			say("502 unknown")
		}
	}
}

// Until TLS begins, anybody on the way can answer.
func TestAnswersBeforeTLSHaveAnEnd(t *testing.T) {
	const most = 16 << 20
	for name, c := range map[string]struct {
		begin, more string
		isRight     bool
	}{
		"one line":      {"220 ", "a", false},
		"many lines":    {"220-hello\r\n", " a line\r\n", false},
		"after AUTH":    {"220 ready\r\n234-", "a", false},
		"a long notice": {"220-hello\r\n" + strings.Repeat(" a line\r\n", 1000) + "220 ready\r\n234 go on\r\n", "", true},
	} {
		t.Run(name, func(t *testing.T) {
			ours, theirs := net.Pipe()
			sent := make(chan int)
			go func() { _, _ = io.Copy(io.Discard, theirs) }()
			go func() {
				count, err := io.WriteString(theirs, c.begin)
				for more := strings.Repeat(c.more, 1000); err == nil && more != "" && count < most; {
					var n int
					n, err = io.WriteString(theirs, more)
					count += n
				}
				if !c.isRight {
					_ = theirs.Close()
				}
				sent <- count
			}()
			err := beginTLS(ours)
			_ = ours.Close()
			if c.isRight {
				if <-sent; err != nil {
					t.Error(err)
				}
				return
			}
			if e := wantCode(t, err, wire.CodeRemoteError); !strings.Contains(e.Message, "before TLS begins") {
				t.Error(err)
			}
			if count := <-sent; count >= most {
				t.Errorf("read %d bytes", count)
			}
		})
	}
}

// atEachKind runs a test with each kind of connection. Nothing of one is left for the next.
func atEachKind(t *testing.T, r *Runtime, s *fakeStore, test func(t *testing.T, kind tlsKind)) {
	for _, kind := range tlsKinds {
		t.Run(kind.name, func(t *testing.T) {
			test(t, kind)
			all, _ := s.Connections()
			for _, c := range all {
				_ = s.Delete(c.ID)
				r.Invalidate(c.ID)
			}
		})
	}
}

func (k tlsKind) connect(s *fakeStore, id string, options map[string]string) string {
	_ = s.Add(store.Connection{ID: id, Label: id, Type: k.typ, Root: k.root, Options: options})
	return id
}

func list(r *Runtime, id string) error {
	_, err := r.List(context.Background(), id, "")
	return err
}

// wantQuestion returns the question about a certificate, which has to be this one.
func wantQuestion(t *testing.T, err error, shown *tls.Certificate) *wire.Challenge {
	t.Helper()
	c := wantChallenge(t, err)
	if c.Certificate == nil || c.Fingerprint != testtls.Fingerprint(shown) {
		t.Fatalf("the question is about %+v", c)
	}
	return c
}

func sayYes(t *testing.T, r *Runtime, c *wire.Challenge) {
	t.Helper()
	if err := r.Answer(context.Background(), c.ID, c.NeedsReplace()); err != nil {
		t.Fatal(err)
	}
}

// Nobody gets a password, a key, a token or any request before the user has accepted the certificate.
func TestNothingIsSentBeforeTheYes(t *testing.T) {
	r, s := testRuntime(t, nil)
	hour := time.Hour
	faults := map[string]struct {
		by     *testtls.Authority
		change func(*x509.Certificate)
		why    []string
	}{
		"signed by itself":     {why: []string{"signed it itself"}},
		"an unknown authority": {by: unknown, why: []string{"It says that “Home of somebody” has signed it. Anybody can write that, and nothing that the server has shown leads to somebody whom this computer trusts."}},
		"another name": {by: known, change: func(c *x509.Certificate) { c.IPAddresses, c.DNSNames = nil, []string{"nas.example", "other.example"} },
			why: []string{"for “nas.example” and “other.example”, and not for 127.0.0.1"}},
		"no name at all":   {change: func(c *x509.Certificate) { c.IPAddresses = nil }, why: []string{"does not say for which address", "signed it itself"}},
		"run out":          {by: known, change: func(c *x509.Certificate) { c.NotBefore, c.NotAfter = time.Now().Add(-3*hour), time.Now().Add(-hour) }, why: []string{"has run out"}},
		"not valid yet":    {by: known, change: func(c *x509.Certificate) { c.NotBefore, c.NotAfter = time.Now().Add(hour), time.Now().Add(3*hour) }, why: []string{"not valid yet"}},
		"an old signature": {change: func(c *x509.Certificate) { c.SignatureAlgorithm = x509.SHA1WithRSA }, why: []string{"signed it itself", "old way (SHA-1)"}},
		"not for servers":  {by: known, change: func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }, why: []string{"something else than a server"}},
		"everything at once": {change: func(c *x509.Certificate) {
			c.IPAddresses, c.NotBefore, c.NotAfter = nil, time.Now().Add(-3*hour), time.Now().Add(-hour)
		}, why: []string{"has run out", "does not say for which address", "signed it itself"}},
	}
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		for name, fault := range faults {
			t.Run(name, func(t *testing.T) {
				shown := testtls.Certificate(t, fault.by, fault.change)
				server, options := kind.start(t, shown)
				id := kind.connect(s, "c_first", options)
				c := wantQuestion(t, list(r, id), shown)
				why := strings.Join(c.Certificate.Why, "\n")
				if len(c.Certificate.Why) != len(fault.why) || slices.ContainsFunc(fault.why, func(text string) bool { return !strings.Contains(why, text) }) {
					t.Errorf("why: %s", why)
				}
				if c.Address != server.Address() || c.OldFingerprint != "" || c.KeyType != "" || c.Certificate.Question == nil {
					t.Errorf("the question: %+v", c)
				}
				if again := wantQuestion(t, list(r, id), shown); again.ID != c.ID {
					t.Error("each try asks a new question")
				}
				if got := server.Received(); got != "" {
					t.Fatalf("the server has got %q", got)
				}
				sayYes(t, r, c)
				if err := list(r, id); err != nil {
					t.Fatal(err)
				}
				if server.Received() == "" {
					t.Error("the test does not see what the server gets")
				}
				_ = s.Delete(id)
				r.Invalidate(id)
			})
		}
	})
}

// marked gives a connection something by which its requests can be told from those of others.
func (k tlsKind) marked(options map[string]string) map[string]string {
	other := maps.Clone(options)
	switch k.typ {
	case "http":
		other["headers"] = "X-Who,somebody-else"
	case "s3":
		other["access_key_id"] = "somebody-else"
	default:
		other["user"] = "somebody-else"
	}
	return other
}

// isOfOther reports whether something of a marked connection is in what a server has got. The name is in base64 in a sign-in over HTTP.
func isOfOther(got string) bool {
	return strings.Contains(got, "somebody-else") || strings.Contains(got, strings.TrimRight(base64.StdEncoding.EncodeToString([]byte("somebody-else:")), "=")[:12])
}

// A yes is for one connection. Another one to the same server asks its own question, also if both are opened in the same moment, and nothing
// of it goes to the server meanwhile.
func TestYesIsForOneConnection(t *testing.T) {
	r, s := testRuntime(t, nil)
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		shown := testtls.Certificate(t, nil, nil)
		server, options := kind.start(t, shown)
		first, second := kind.connect(s, "c_first", options), kind.connect(s, "c_second", kind.marked(options))
		question := wantQuestion(t, list(r, first), shown)
		other := wantQuestion(t, list(r, second), shown)
		if other.ID == question.ID {
			t.Fatal("two connections have one question")
		}
		sayYes(t, r, question)
		if err := list(r, first); err != nil {
			t.Fatal(err)
		}
		if again := wantQuestion(t, list(r, second), shown); again.ID != other.ID {
			t.Error("the question of the second connection is another one after the answer to the first")
		}
		var all sync.WaitGroup
		for range 4 {
			all.Go(func() {
				for range 8 {
					r.Invalidate(first)
					if err := list(r, first); err != nil && wire.CodeOf(err) != wire.CodeRemoteTimeout {
						t.Errorf("the first one: %v", err)
					}
				}
			})
			all.Go(func() {
				for range 8 {
					r.Invalidate(second)
					if err := list(r, second); wire.CodeOf(err) != wire.CodeTrustRequired {
						t.Errorf("the second one: %v", err)
					}
				}
			})
		}
		all.Wait()
		if got := server.Received(); got == "" || isOfOther(got) {
			t.Errorf("the server has got %q", got)
		}
		sayYes(t, r, wantQuestion(t, list(r, second), shown))
		if err := list(r, second); err != nil || !isOfOther(server.Received()) {
			t.Errorf("the second one after its own yes: %v", err)
		}
	})
}

// A yes is for one address. If the server sends us on to another one, that gets nothing, even if it shows the same certificate and has its key.
func TestYesIsForOneAddress(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	for _, typ := range []string{"webdav", "http", "s3", "swift"} {
		t.Run(typ, func(t *testing.T) {
			elsewhere := testtls.NewFront(t, shown, startDAV(t))
			sendsOn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/auth/v1.0" { // of Swift, which names the server of the files itself
					w.Header().Set("X-Storage-Url", "https://"+elsewhere.Address()+"/v1/AUTH_me")
					w.Header().Set("X-Auth-Token", "token-1")
					return
				}
				http.Redirect(w, r, "https://"+elsewhere.Address()+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			t.Cleanup(sendsOn.Close)
			server := testtls.NewFront(t, shown, hostOf(sendsOn))
			address := "https://" + server.Address()
			options := map[string]map[string]string{"webdav": davOptions(address), "http": {"url": address}, "s3": s3Options(address),
				"swift": {"auth": address + "/auth/v1.0", "user": "me", "key": secretOfTests, "auth_version": "1"}}[typ]
			root := ""
			if typ == "s3" {
				root = s3test.Bucket
			}
			id := tlsKind{typ: typ, root: root}.connect(s, "c_"+typ, options)
			sayYes(t, r, wantQuestion(t, list(r, id), shown))
			err := wantCode(t, list(r, id), wire.CodeRemoteUnreachable)
			if !strings.Contains(err.Message, "sent filebridge on to another one, "+elsewhere.Address()) {
				t.Error(err)
			}
			if server.Received() == "" {
				t.Error("the server of the connection was not asked")
			}
			if got := elsewhere.Received(); got != "" {
				t.Errorf("the other server has got %q", got)
			}
		})
	}
}

// If a server shows another certificate later, that is another question, which says so. One that this computer trusts is none.
func TestServerGetsAnotherCertificate(t *testing.T) {
	r, s := testRuntime(t, nil)
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		first, second := testtls.Certificate(t, nil, nil), testtls.Certificate(t, unknown, nil)
		server, options := kind.start(t, first)
		id := kind.connect(s, "c_1", options)
		sayYes(t, r, wantQuestion(t, list(r, id), first))
		if err := list(r, id); err != nil {
			t.Fatal(err)
		}
		server.Received()

		server.Show(second) // between two requests of an open connection
		c := wantQuestion(t, list(r, id), second)
		if c.OldFingerprint != testtls.Fingerprint(first) {
			t.Errorf("the old one: %q", c.OldFingerprint)
		}
		if err := r.Answer(t.Context(), c.ID, false); wire.CodeOf(err) != wire.CodeTrustRequired {
			t.Errorf("an answer that does not say \"replace\": %v", err)
		}
		wantQuestion(t, list(r, id), second)
		if got := server.Received(); got != "" {
			t.Errorf("before the second yes, the server has got %q", got)
		}
		server.Show(first) // it was somebody in between, who has gone away
		if err := list(r, id); err != nil {
			t.Errorf("with the accepted certificate: %v", err)
		}
		server.Show(second)
		sayYes(t, r, wantQuestion(t, list(r, id), second))
		if err := list(r, id); err != nil {
			t.Fatal(err)
		}
		server.Received()
		server.Show(first) // which is forgotten
		wantQuestion(t, list(r, id), first)
		if got := server.Received(); got != "" {
			t.Errorf("with the first certificate once more, the server has got %q", got)
		}
		server.Show(testtls.Certificate(t, known, nil))
		if err := list(r, id); err != nil {
			t.Errorf("a certificate that this computer trusts: %v", err)
		}
	})
}

// Somebody in between can also wait for a list or a file of FTP, which has a connection of its own.
func TestSomebodyElseSendsTheListOfFTP(t *testing.T) {
	r, s := testRuntime(t, nil)
	for i, isExplicit := range []bool{true, false} {
		shown := testtls.Certificate(t, nil, nil)
		server, options := startFTP(t, shown, isExplicit)
		id := tlsKind{typ: "ftp"}.connect(s, fmt.Sprintf("c_ftp%d", i), options)
		sayYes(t, r, wantQuestion(t, list(r, id), shown))
		if err := list(r, id); err != nil {
			t.Fatal(err)
		}
		server.mu.Lock()
		goesOn := server.lists
		server.onFTP = testtls.Certificate(t, nil, nil)
		server.mu.Unlock()
		if goesOn == 0 {
			t.Error("the list did not go on with the session of the commands, so the test says nothing about older sessions")
		}
		listing, err := r.List(t.Context(), id, "")
		if e := wantCode(t, err, wire.CodeRemoteUnreachable); !strings.Contains(e.Message, "a moment ago") {
			t.Errorf("%v (%v)", err, listing)
		}
		server.mu.Lock()
		server.onFTP = nil
		server.mu.Unlock()
		if err := list(r, id); err != nil {
			t.Errorf("after that: %v", err)
		}
	}
}

// What is built on a connection has its yes, and what it does not have is asked for that connection.
func TestYesBelowOtherConnections(t *testing.T) {
	r, s := testRuntime(t, nil)
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		if kind.name != "WebDAV" && kind.name != "FTP, explicit TLS" && kind.name != "Swift" {
			return
		}
		{
			shown := testtls.Certificate(t, nil, nil)
			server, options := kind.start(t, shown)
			base, other := kind.connect(s, "c_base", options), kind.connect(s, "c_other", kind.marked(options))
			parts := map[string][]string{"combine": {"part"}}
			isLeftOut := func(typ string) bool {
				// The first one is not there, see TestCompressNeedsRealFolders. The other one leaves a file open, which Windows does not delete at the end.
				return typ == "compress" && kind.typ == "swift" || typ == "cache" && runtime.GOOS == "windows"
			}
			for typ, options := range wrappers(base + ":") {
				s.add("w_"+typ, typ, options)
				if isLeftOut(typ) {
					continue
				}
				err := openAndList(r, "w_"+typ, parts[typ]...)
				if err == nil {
					t.Errorf("%s asks nothing", typ)
					continue
				}
				e := wantCode(t, err, wire.CodeTrustRequired)
				if e.Details.Connection != base || e.Details.Challenge.Fingerprint != testtls.Fingerprint(shown) {
					t.Errorf("%s: %+v", typ, e.Details)
				}
			}
			if got := server.Received(); got != "" {
				t.Fatalf("the server has got %q", got)
			}
			sayYes(t, r, wantQuestion(t, list(r, base), shown))
			for typ := range wrappers("") {
				if isLeftOut(typ) {
					continue
				}
				if err := openAndList(r, "w_"+typ, parts[typ]...); err != nil {
					t.Errorf("%s after the yes: %v", typ, err)
				}
			}
			// Two connections to the same server side by side in one, of which only the first has a yes.
			server.Received()
			s.add("w_both", "combine", map[string]string{"upstreams": `"one=` + base + `:" "two=` + other + `:"`})
			for range 5 {
				if e := wantCode(t, openAndList(r, "w_both", "one", "two"), wire.CodeTrustRequired); e.Details.Connection != other {
					t.Errorf("both: %+v", e.Details)
				}
			}
			if got := server.Received(); isOfOther(got) {
				t.Errorf("the server has got %q", got)
			}
		}
	})
}

// openAndList lists the root of a connection as rclone opens it, or of a combine its parts.
func openAndList(r *Runtime, id string, parts ...string) error {
	return r.use(context.Background(), id, func(ctx context.Context, f fs.Fs) error {
		_, err := f.List(ctx, "")
		for _, part := range parts {
			if err == nil {
				_, err = f.List(ctx, part)
			}
		}
		if errors.Is(err, fs.ErrorDirNotFound) || err != nil && strings.Contains(err.Error(), "undecryptable") {
			return nil // the server has answered
		}
		return err
	})
}

// A yes can be taken back, and it goes with the address and with the connection.
func TestYesIsTakenBack(t *testing.T) {
	r, s := testRuntime(t, nil)
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		shown := testtls.Certificate(t, nil, nil)
		server, options := kind.start(t, shown)
		id := kind.connect(s, "c_1", options)
		accept := func() {
			t.Helper()
			sayYes(t, r, wantQuestion(t, list(r, id), shown))
			if err := list(r, id); err != nil {
				t.Fatal(err)
			}
		}
		wantCode(t, r.TakeBack(id), wire.CodeNotFound)
		accept()
		if err := r.TakeBack(id); err != nil {
			t.Fatal(err)
		}
		server.Received()
		c := wantQuestion(t, list(r, id), shown)
		if got := strings.ReplaceAll(server.Received(), "QUIT\n", ""); c.OldFingerprint != "" || got != "" { // the old connection says good-bye
			t.Errorf("the certificate still counts, and the server has got %q", got)
		}
		// An answer that comes after the address has changed, first in the moment before the runtime knows of that.
		elsewhere := map[string]string{"url": "https://nas.example", "endpoint": "https://nas.example", "auth": "https://nas.example", "host": "nas.example"}
		if err := s.Memory.Edit(id, nil, withOptions(elsewhere)); err != nil {
			t.Fatal(err)
		}
		wantCode(t, r.Answer(t.Context(), c.ID, false), wire.CodeNotFound)
		if err := s.Memory.Edit(id, nil, withOptions(options)); err != nil {
			t.Fatal(err)
		}
		c = wantQuestion(t, list(r, id), shown)
		if err := r.Edit(id, nil, withOptions(elsewhere)); err != nil {
			t.Fatal(err)
		}
		wantCode(t, r.Answer(t.Context(), c.ID, false), wire.CodeNotFound)
		if err := r.Edit(id, nil, withOptions(options)); err != nil {
			t.Fatal(err)
		}
		accept()
		if err := r.Edit(id, nil, withOptions(map[string]string{"user": "me"})); err != nil {
			t.Fatal(err)
		}
		if err := list(r, id); err != nil {
			t.Errorf("after a change that leaves the address: %v", err)
		}
		if err := r.Edit(id, nil, withOptions(elsewhere)); err != nil {
			t.Fatal(err)
		}
		if err := r.Edit(id, nil, withOptions(options)); err != nil {
			t.Fatal(err)
		}
		if c := wantQuestion(t, list(r, id), shown); c.OldFingerprint != "" {
			t.Error("a certificate has stayed for an address that the connection had before")
		}
	})
}

// For all other kinds of connections there is no exception, and the error says what helps.
func TestNoYesForOtherKinds(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, unknown, nil)
	server := testtls.NewFront(t, shown, startDAV(t))
	address := "https://" + server.Address()
	for typ, options := range map[string]map[string]string{
		"seafile":  {"url": address, "user": "me@example.com", "pass": obscure.MustObscure(secretOfTests)},
		"qingstor": {"access_key_id": "me", "secret_access_key": secretOfTests, "endpoint": address},
		"koofr":    {"provider": "other", "endpoint": address, "user": "me", "password": obscure.MustObscure(secretOfTests)},
	} {
		t.Run(typ, func(t *testing.T) {
			err := wantCode(t, list(r, s.add("c_"+typ, typ, options)), wire.CodeRemoteUnreachable)
			if !strings.Contains(err.Message, "filebridge makes no exception for this kind of connection") || err.Details != nil {
				t.Errorf("%v %+v", err, err.Details)
			}
			if got := server.Received(); got != "" {
				t.Errorf("the server has got %q", got)
			}
		})
	}
}

// The texts of an import say for which providers filebridge asks.
func TestWhereACertificateCanBeAccepted(t *testing.T) {
	address := map[string]string{"url": "https://nas.example", "endpoint": "https://nas.example", "auth": "https://nas.example/auth", "host": "nas.example", "explicit_tls": "true"}
	for _, provider := range fs.Registry {
		if servers := tlsServers(provider.Name, "c_1", configmap.Simple(address)); len(servers) > 0 != policy.AsksAboutCertificate(provider.Name) {
			t.Errorf("%s: %+v", provider.Name, servers)
		}
	}
	for text, want := range map[string]string{
		"https://İstanbul.example": "xn--istanbul-o0e.example:443", "https://nas.example.": "nas.example.:443", "https://my_nas:5006": "my_nas:5006", "https://[FE80::1%25eth0]": "[fe80::1%eth0]:443",
		"https://NAS.Example": "nas.example:443", "https://nas.example:5006/dav": "nas.example:5006", "https://me:secret@nas.example": "nas.example:443", "https://[fe80::1]:8443/x": "[fe80::1]:8443",
		"https://bücher.example": "xn--bcher-kva.example:443", "http://nas.example": "", "https://": "", "nas.example": "", "https://%zz": "", "": "",
	} {
		if got, _ := httpsAddress(text); got != want {
			t.Errorf("%q: %q and not %q", text, got, want)
		}
		if want == "" {
			continue
		}
		// It has to be where the library goes, or the question would be about another server, and no yes would ever count.
		dialed := ""
		client := http.Client{Transport: &http.Transport{DialTLSContext: func(_ context.Context, _, address string) (net.Conn, error) {
			dialed = address
			return nil, errStopping
		}}}
		if _, err := client.Get(text); err == nil || strings.ToLower(dialed) != want {
			t.Errorf("%q: the library goes to %q, and the question is about %q", text, dialed, want)
		}
	}
}

// A connection with an accepted certificate is opened in another way, and so is every one to an S3 server at home. Whether its root is a file or
// is not there comes out as without TLS, also for what is built on it.
func TestRootsOfConnectionsWithACertificate(t *testing.T) {
	r, s := testRuntime(t, nil)
	dav := startDAV(t)
	req, err := http.NewRequest(http.MethodPut, "http://"+dav+"/docs/a.txt", strings.NewReader("a"))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("me", secretOfTests)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatal(resp, err)
	}
	_ = resp.Body.Close()
	shown := testtls.Certificate(t, nil, nil)
	for typ, server := range map[string]struct {
		address, above string
		options        func(address string) map[string]string
	}{
		"webdav": {dav, "", davOptions}, "s3": {startStore(t), s3test.Bucket + "/", s3Options},
	} {
		front := testtls.NewFront(t, shown, server.address)
		for i, root := range []string{"docs", "docs/", "docs/a.txt", "docs/none", "none/none"} {
			var found [2]string
			for n, address := range []string{"http://" + server.address, "https://" + front.Address()} {
				id := tlsKind{typ: typ, root: server.above + root}.connect(s, fmt.Sprintf("c_%s%d%d", typ, i, n), server.options(address))
				if n == 1 {
					sayYes(t, r, wantQuestion(t, list(r, id), shown))
				}
				listing, err := r.List(t.Context(), id, "")
				found[n] = string(wire.CodeOf(err))
				for _, e := range listing.Entries {
					found[n] += " " + e.Path
				}
			}
			if found[0] != found[1] || root == "docs/a.txt" && found[1] != string(wire.CodeNotAFolder) || root == "docs" && !strings.HasSuffix(found[1], " a.txt") {
				t.Errorf("%s, root %q: %q without TLS, and %q with it", typ, root, found[0], found[1])
			}
		}
	}
}

// People write the name of a server as they like, and the library takes it as it is. A yes counts all the same.
func TestYesForAnAddressInCapitals(t *testing.T) {
	r, s := testRuntime(t, nil)
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		if kind.typ == "swift" {
			return // the server of the test sends us on to another name
		}
		shown := testtls.Certificate(t, nil, nil)
		server, options := kind.start(t, shown)
		for name, value := range options {
			options[name] = strings.ReplaceAll(value, "127.0.0.1", "LOCALHOST")
		}
		id := kind.connect(s, "c_1", options)
		c := wantQuestion(t, list(r, id), shown)
		if _, port, _ := net.SplitHostPort(server.Address()); c.Address != "localhost:"+port {
			t.Errorf("the question is about %q", c.Address)
		}
		sayYes(t, r, c)
		if err := list(r, id); err != nil {
			t.Error(err)
		}
	})
}

// For the sign-in of Windows, rclone puts something of its own around the transport.
func TestSignInOfWindowsAtAServerWithItsOwnCertificate(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	front := testtls.NewFront(t, shown, startDAV(t))
	options := davOptions("https://" + front.Address())
	options["vendor"] = "sharepoint-ntlm"
	id := tlsKind{typ: "webdav"}.connect(s, "c_1", options)
	sayYes(t, r, wantQuestion(t, list(r, id), shown))
	if got := front.Received(); got != "" {
		t.Errorf("before the yes, the server has got %q", got)
	}
	// The server of the test does not know this way to sign in, but it is asked.
	if wantCode(t, list(r, id), wire.CodeRemoteAuthFailed); !strings.Contains(front.Received(), "PROPFIND / ") {
		t.Error("the yes does not count")
	}
}

// rclone reads the files of an object store over a second client if they have an address of their own. The yes counts for that too.
func TestDownloadAddressOfAnObjectStore(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	front := testtls.NewFront(t, shown, startStore(t))
	options := s3Options("https://" + front.Address())
	options["download_url"] = "https://" + front.Address() + "/" + s3test.Bucket + "/"
	id := tlsKind{typ: "s3", root: s3test.Bucket}.connect(s, "c_1", options)
	sayYes(t, r, wantQuestion(t, list(r, id), shown))
	front.Received()
	err := r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
		file, err := b[0].Fs.NewObject(ctx, "docs/a.txt")
		if err != nil {
			return err
		}
		content, err := file.Open(ctx)
		if err != nil {
			return err
		}
		return content.Close()
	})
	if got := front.Received(); err != nil || !strings.Contains(got, "GET /"+s3test.Bucket+"/docs/a.txt HTTP") {
		t.Errorf("%v; the server has got %q", err, got)
	}
}

// The address for downloads is in the options too, so the error must not say that a server has sent us on.
func TestDownloadAddressWithItsOwnCertificate(t *testing.T) {
	r, s := testRuntime(t, nil)
	address := startStore(t)
	front, files := testtls.NewFront(t, testtls.Certificate(t, known, nil), address), testtls.NewFront(t, testtls.Certificate(t, nil, nil), address)
	options := s3Options("https://" + front.Address())
	options["download_url"] = "https://" + files.Address() + "/" + s3test.Bucket + "/"
	id := tlsKind{typ: "s3", root: s3test.Bucket}.connect(s, "c_1", options)
	err := r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
		file, err := b[0].Fs.NewObject(ctx, "docs/a.txt")
		if err != nil {
			return err
		}
		_, err = file.Open(ctx)
		return err
	})
	e := wantCode(t, err, wire.CodeRemoteUnreachable)
	if !strings.Contains(e.Message, "certificate of "+files.Address()+", from which this connection downloads its files") || strings.Contains(e.Message, "sent filebridge on") || e.Details != nil {
		t.Errorf("%v %+v", e, e.Details)
	}
	if got := files.Received(); got != "" {
		t.Errorf("it has got %q", got)
	}
}

// Behind a proxy, the same address can be another server, so a yes counts only for the way that it was given for. And the certificate of the
// proxy itself never becomes a question about the server.
func TestCertificateBehindAProxyOfFTP(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	server, options := startFTP(t, shown, true)
	startProxy := func() string {
		proxy := listen(t)
		go func() {
			for {
				c, err := proxy.Accept()
				if err != nil {
					return
				}
				go connectProxy(c, "") // a list has a port of its own
			}
		}()
		return proxy.Addr().String()
	}
	proxy := startProxy()
	options["http_proxy"] = "http://" + proxy
	id := tlsKind{typ: "ftp"}.connect(s, "c_1", options)
	c := wantQuestion(t, list(r, id), shown)
	if c.Address != server.Address()+" via "+proxy {
		t.Errorf("the question is about %q", c.Address)
	}
	sayYes(t, r, c)
	if err := list(r, id); err != nil {
		t.Fatal(err)
	}
	server.Received()
	if err := r.Edit(id, nil, withOptions(map[string]string{"http_proxy": "http://" + startProxy()})); err != nil {
		t.Fatal(err)
	}
	if c := wantQuestion(t, list(r, id), shown); c.OldFingerprint != "" {
		t.Errorf("the yes counts for another way: %+v", c)
	}
	own := testtls.NewFront(t, testtls.Certificate(t, nil, nil), proxy)
	if err := r.Edit(id, nil, withOptions(map[string]string{"http_proxy": "https://" + own.Address()})); err != nil {
		t.Fatal(err)
	}
	e := wantCode(t, list(r, id), wire.CodeRemoteUnreachable)
	if e.Details != nil || !strings.Contains(e.Message, "the certificate of the proxy "+own.Address()) || strings.Contains(e.Message, "between you and the server") {
		t.Errorf("%v %+v", e, e.Details)
	}
	if got := strings.ReplaceAll(server.Received(), "QUIT\n", ""); got != "" {
		t.Errorf("the server has got %q", got)
	}
}

// disable_tls13 is for servers that end a connection which offers TLS 1.3. The second look has to go without it too, or behind a proxy, where only
// that look can say whose certificate it was, nobody would ever be asked.
func TestQuestionWithoutTLS13(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	server, options := startFTP(t, shown, true)
	server.isOld = true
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
	options["disable_tls13"], options["http_proxy"] = "true", "http://"+proxy.Addr().String()
	id := tlsKind{typ: "ftp"}.connect(s, "c_1", options)
	sayYes(t, r, wantQuestion(t, list(r, id), shown))
	if err := list(r, id); err != nil {
		t.Error(err)
	}
}

// What the engine asks by itself to explain a refusal goes over a transport of its own, and the yes counts for that too.
func TestDigestAtAServerWithItsOwnCertificate(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Digest realm="files", nonce="abc="`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	shown := testtls.Certificate(t, nil, nil)
	front := testtls.NewFront(t, shown, hostOf(server))
	id := tlsKind{typ: "webdav", root: "docs"}.connect(s, "c_1", davOptions("https://"+front.Address()))
	sayYes(t, r, wantQuestion(t, list(r, id), shown))
	if e := wantCode(t, list(r, id), wire.CodeRemoteAuthFailed); !strings.Contains(e.Message, `only as "Digest"`) {
		t.Error(e)
	}
}

// remembered is what the engine remembers, see TrustedServers.
type remembered struct {
	mu   sync.Mutex
	keys map[place]string
}

func (m *remembered) KeyAt(connection, address string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keys[place{connection, address}]
}

func (m *remembered) Trusts(connection, address, key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := place{connection, address}
	before := m.keys[at]
	m.keys[at] = key
	return before == ""
}

func remember(r *Runtime) *remembered {
	m := &remembered{keys: map[place]string{}}
	r.Remember(m)
	return m
}

// If this computer has trusted a server until now, and something else answers there, that is not the usual question about a server at home. Only
// "replace" is a yes, also after a first yes was taken back. Whoever has never reached the server gets the usual one.
func TestServerThatThisComputerHasTrusted(t *testing.T) {
	r, s := testRuntime(t, nil)
	m := remember(r)
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		good, bad := testtls.Certificate(t, known, nil), testtls.Certificate(t, unknown, nil)
		server, options := kind.start(t, bad)
		id, never := kind.connect(s, "c_1", options), kind.connect(s, "c_never", kind.marked(options))
		usual := func(id string) *wire.Challenge {
			t.Helper()
			c := wantQuestion(t, list(r, id), bad)
			if c.NeedsReplace() || !strings.Contains(c.Certificate.Question.Title, "Is this your server") {
				t.Errorf("%s: %+v", id, c.Certificate.Question)
			}
			return c
		}
		first := usual(id)
		if len(m.keys) != 0 {
			t.Errorf("a certificate that nobody trusts was noted: %v", m.keys)
		}
		server.Show(good)
		if err := list(r, id); err != nil {
			t.Fatal(err)
		}
		server.Show(bad)
		server.Received()
		again := func() *wire.Challenge {
			t.Helper()
			c := wantQuestion(t, list(r, id), bad)
			if c.OldFingerprint != "" || c.Certificate.Question.Word != "replace" || !strings.Contains(c.Certificate.Question.Title, "does not trust "+server.Address()+" any more") {
				t.Errorf("%+v", c.Certificate.Question)
			}
			return c
		}
		c := again()
		if c.ID == first.ID {
			t.Error("the usual question of before lives on")
		}
		wantCode(t, r.Answer(t.Context(), first.ID, false), wire.CodeNotFound)
		if e := wantCode(t, r.Answer(t.Context(), c.ID, false), wire.CodeTrustRequired); !strings.Contains(e.Message, "does not trust "+server.Address()+" any more") {
			t.Error(e)
		}
		mild := usual(never)
		if got := server.Received(); strings.ReplaceAll(got, "QUIT\n", "") != "" {
			t.Errorf("the server has got %q", got)
		}
		sayYes(t, r, c)
		if err := list(r, id); err != nil {
			t.Fatal(err)
		}
		if err := r.TakeBack(id); err != nil {
			t.Fatal(err)
		}
		again()
		// A certificate that only the user has accepted is none that this computer trusts.
		sayYes(t, r, mild)
		if err := list(r, never); err != nil || m.KeyAt(never, server.Address()) != "" {
			t.Errorf("%v, noted: %v", err, m.keys)
		}
		// The same connection at an address where nobody has trusted anything.
		elsewhere, others := kind.start(t, bad)
		if err := r.Edit(id, nil, withOptions(others)); err != nil {
			t.Fatal(err)
		}
		if usual(id).Address != elsewhere.Address() {
			t.Error("the question is about the address of before")
		}
		clear(m.keys)
	})
}

// What is built on a connection is not asked for by itself, and still it is the connection below that was trusted.
func TestTrustedBelowOtherConnections(t *testing.T) {
	r, s := testRuntime(t, nil)
	m := remember(r)
	bad := testtls.Certificate(t, unknown, nil)
	server := testtls.NewFront(t, testtls.Certificate(t, known, nil), startDAV(t))
	base := tlsKind{typ: "webdav"}.connect(s, "c_base", davOptions("https://"+server.Address()))
	s.add("w_crypt", "crypt", wrappers(base + ":")["crypt"])
	if err := openAndList(r, "w_crypt"); err != nil || m.KeyAt(base, server.Address()) == "" {
		t.Fatalf("%v, %v", err, m.keys)
	}
	server.Show(bad)
	e := wantCode(t, openAndList(r, "w_crypt"), wire.CodeTrustRequired)
	if e.Details.Connection != base || !e.Details.Challenge.NeedsReplace() {
		t.Errorf("%+v %+v", e.Details, e.Details.Challenge)
	}
}

// A certificate that this computer has trusted until its last day, with the same key: it is the server that the user knows, so a button is
// enough. With anything else wrong, or with another key, it is not.
func TestTrustedCertificateHasRunOut(t *testing.T) {
	r, s := testRuntime(t, nil)
	m := remember(r)
	until := time.Now().Add(3 * time.Second)
	short := testtls.Certificate(t, known, func(c *x509.Certificate) { c.NotAfter = until })
	for _, kind := range []tlsKind{tlsKinds[0], tlsKinds[len(tlsKinds)-1]} {
		server, options := kind.start(t, short)
		id := kind.connect(s, "c_"+kind.typ, options)
		if err := list(r, id); err != nil {
			t.Fatal(err)
		}
		defer func() {
			server.Cut()
			server.Received()
			c := wantQuestion(t, list(r, id), short)
			if c.NeedsReplace() || c.Certificate.Question.Title != "The certificate of "+server.Address()+" has run out" || len(c.Certificate.Why) != 1 {
				t.Errorf("%+v %q", c.Certificate.Question, c.Certificate.Why)
			}
			if got := server.Received(); got != "" {
				t.Errorf("the server has got %q", got)
			}
			sayYes(t, r, c)
			if err := list(r, id); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(time.Until(until.Truncate(time.Second).Add(time.Second))) // a certificate knows only whole seconds
	hour := time.Hour
	old := func(c *x509.Certificate) { c.NotBefore, c.NotAfter = time.Now().Add(-3*hour), time.Now().Add(-hour) }
	for name, test := range map[string]struct {
		by      *testtls.Authority
		change  func(*x509.Certificate)
		sameKey bool
	}{
		"another key": {known, old, false}, "nobody knows who has signed it": {unknown, old, true},
		"for another name": {known, func(c *x509.Certificate) { old(c); c.IPAddresses = nil }, true}, "still valid": {unknown, nil, true},
	} {
		leaf, err := x509.ParseCertificate(testtls.Certificate(t, test.by, test.change).Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		before := certificate.Before{Key: "another one"}
		if test.sameKey {
			before.Key = certificate.KeyOf(leaf)
		}
		if q := certificate.Ask([]*x509.Certificate{leaf}, "127.0.0.1:443", "127.0.0.1", before).Question; q.Word == "" {
			t.Errorf("%s: %+v", name, q)
		}
	}
	if len(m.keys) != 2 {
		t.Errorf("noted: %v", m.keys)
	}
}

// Nobody can be asked about a certificate that cannot be read. The error says what helps, comes at once, and what waits goes on when the server
// has another one. A web page with a root is no file because of it.
func TestCertificateThatNobodyCanRead(t *testing.T) {
	r, s := testRuntime(t, nil)
	atEachKind(t, r, s, func(t *testing.T, kind tlsKind) {
		// A number that begins with more than half a byte would have a zero before it, and stay positive.
		good := testtls.Certificate(t, nil, func(c *x509.Certificate) { c.SerialNumber = big.NewInt(0x1122334455667788) })
		content := bytes.Clone(good.Certificate[0])
		at := bytes.Index(content, good.Leaf.SerialNumber.Bytes())
		content[at] |= 0x80 // a negative serial number, as some old devices make it
		server, options := kind.start(t, &tls.Certificate{Certificate: [][]byte{content}, PrivateKey: good.PrivateKey, Leaf: &x509.Certificate{}})
		id := kind.connect(s, "c_1", options)
		begin := time.Now()
		e := wantCode(t, list(r, id), wire.CodeRemoteUnreachable)
		if e.Details != nil || !strings.HasPrefix(e.Message, server.Address()+" shows a certificate that is made in a wrong way") || !strings.Contains(e.Message, "negative serial number") {
			t.Errorf("%v %+v", e, e.Details)
		}
		if took := time.Since(begin); took > 2*time.Second {
			t.Errorf("after %s", took)
		}
		if got := server.Received(); got != "" {
			t.Errorf("the server has got %q", got)
		}
		server.Show(good)
		wantQuestion(t, list(r, id), good)
	})
}

// Two servers in one step, as in a copy from one to the other. FTP does not say whose certificate was refused, and one of them takes no more
// connections. The question must never show the certificate of the other one for it: after a yes, the password for the first would go to whoever has
// the second.
func TestQuestionIsAboutTheRightServer(t *testing.T) {
	r, s := testRuntime(t, nil)
	first, second, later := testtls.Certificate(t, nil, nil), testtls.Certificate(t, nil, nil), testtls.Certificate(t, nil, nil)
	full, optionsOfFull := startFTP(t, first, true)
	other, optionsOfOther := startFTP(t, second, true)
	ids := []string{tlsKind{typ: "ftp"}.connect(s, "c_full", optionsOfFull), tlsKind{typ: "ftp"}.connect(s, "c_other", optionsOfOther)}
	sayYes(t, r, wantQuestion(t, list(r, ids[0]), first))
	sayYes(t, r, wantQuestion(t, list(r, ids[1]), second))
	both := func() error {
		return r.Use(t.Context(), ids, func(ctx context.Context, b []*Backend) error {
			_, err := b[1].Fs.List(ctx, "")
			return err
		})
	}
	if err := both(); err != nil {
		t.Fatal(err)
	}
	_ = full.listener.Close() // what it has goes on
	other.Show(later)
	err := both()
	if wire.CodeOf(err) == wire.CodeRemoteUnreachable { // the connection of before, which has ended
		err = both()
	}
	c := wantQuestion(t, err, later)
	if c.Address != other.Address() || c.OldFingerprint != testtls.Fingerprint(second) {
		t.Errorf("the certificate of %s is shown for %s: %+v", other.Address(), c.Address, c)
	}
}

// A server can write about the certificate of another one that it needs itself. That is no news about its own.
func TestCertificateInAnAnswer(t *testing.T) {
	r, s := testRuntime(t, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<d:error xmlns:d="DAV:" xmlns:s="http://sabredav.org/ns"><s:message>the disk behind it: tls: failed to verify certificate: x509: x</s:message></d:error>`)
	}))
	defer server.Close()
	front := testtls.NewFront(t, testtls.Certificate(t, known, nil), hostOf(server))
	err := wantCode(t, list(r, tlsKind{typ: "webdav"}.connect(s, "c_1", davOptions("https://"+front.Address()))), wire.CodeRemoteDenied)
	if !strings.Contains(err.Message, "the disk behind it") || strings.Contains(err.Message, "between you and the server") {
		t.Error(err)
	}
}

// The same over FTP and SFTP, where an answer has no type of HTTP. Such a server can keep its files at a service, and says what that has said.
func TestCertificateInAnAnswerOfFTPAndSFTP(t *testing.T) {
	r, s := testRuntime(t, nil)
	const said = "the store behind it: tls: failed to verify certificate: x509: x"
	server, options := startFTP(t, testtls.Certificate(t, known, nil), true)
	server.refusal = "451 " + said
	err := wantCode(t, list(r, tlsKind{typ: "ftp"}.connect(s, "c_1", options)), wire.CodeRemoteError)
	if !strings.Contains(err.Message, "the store behind it") || strings.Contains(err.Message, "this computer does not trust") {
		t.Error(err)
	}
	answer := binary.BigEndian.AppendUint32(nil, 7)
	answer = binary.BigEndian.AppendUint32(answer, 4) // SSH_FX_FAILURE
	answer = append(binary.BigEndian.AppendUint32(answer, uint32(len(said))), said...)
	status := readSFTPStatus(7, append(answer, 0, 0, 0, 0))
	if !strings.Contains(status.Error(), said) {
		t.Fatal(status)
	}
	if err := r.aboutCertificate(t.Context(), fmt.Errorf("list failed: %w", status), []*opening{{id: "c_2"}}); err != nil {
		t.Error(err)
	}
}

// rclone takes the root of a web page for a file if nobody answers, and a transfer from there would fail for good. It has to wait, as for every
// server that is away, and if it was the certificate, there is a question also if the server takes no more connections after that.
func TestRootOfAWebPageThatDoesNotAnswer(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	for answers, code := range map[int]wire.Code{0: wire.CodeRemoteUnreachable, 1: wire.CodeRemoteUnreachable, 2: wire.CodeTrustRequired} {
		listener := listen(t)
		go func() {
			defer func() { _ = listener.Close() }()
			for range answers {
				c, err := listener.Accept()
				if err != nil {
					return
				}
				_ = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*shown}}).Handshake()
				_ = c.Close()
			}
		}()
		options := map[string]string{"url": "https://" + listener.Addr().String()}
		if answers == 0 {
			_ = listener.Close()
		}
		e := wantCode(t, list(r, tlsKind{typ: "http", root: "docs"}.connect(s, fmt.Sprintf("c_%d", answers), options)), code)
		if code == wire.CodeTrustRequired && e.Details.Challenge.Fingerprint != testtls.Fingerprint(shown) {
			t.Errorf("after %d answers: %+v", answers, e.Details.Challenge)
		}
	}
	// One that answers says what its root is, also if it is a file.
	id := tlsKind{typ: "http", root: "a.txt"}.connect(s, "c_file", map[string]string{"url": "https://" + testtls.NewFront(t, testtls.Certificate(t, known, nil), startPage(t)).Address()})
	wantCode(t, list(r, id), wire.CodeNotAFolder)
}

// The certificate of a proxy says nothing about the server behind it, and the error must not either.
func TestCertificateOfAProxyOfTheSystem(t *testing.T) {
	r, _ := testRuntime(t, nil)
	proxy := testtls.NewFront(t, testtls.Certificate(t, unknown, nil), startPage(t))
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "https", Host: proxy.Address()})}}
	_, err := client.Get("https://nas.example/x")
	through := &opening{id: "c_1"}
	through.addTLSServers([]tlsServer{{connection: "c_1", address: "nas.example:443", host: "nas.example", proxyOfThisSystem: proxy.Address()}})
	for name, of := range map[string]*opening{"a server at home": through, "a service": {id: "c_2"}} {
		e := wantCode(t, r.aboutCertificate(t.Context(), err, []*opening{of}), wire.CodeRemoteUnreachable)
		if !strings.Contains(e.Message, "the certificate of the proxy that HTTPS_PROXY names, over which the way to nas.example:443 goes") || strings.Contains(e.Message, "It is for another address") {
			t.Errorf("%s: %s", name, e.Message)
		}
	}
	if got := proxy.Received(); got != "" {
		t.Errorf("the proxy has got %q", got)
	}
}

// A yes counts once and only for a while, and for the certificate that was in the question, also if the server shows another one by then.
func TestAnswerComesTooLate(t *testing.T) {
	r, s := testRuntime(t, func(l *limits) { l.challenge = 2 * time.Second })
	first, second := testtls.Certificate(t, nil, nil), testtls.Certificate(t, nil, nil)
	server := testtls.NewFront(t, first, startDAV(t))
	id := tlsKind{typ: "webdav"}.connect(s, "c_1", davOptions("https://"+server.Address()))
	c := wantQuestion(t, list(r, id), first)
	server.Show(second)
	sayYes(t, r, c)
	wantCode(t, r.Answer(t.Context(), c.ID, false), wire.CodeNotFound)
	gone := tlsKind{typ: "webdav"}.connect(s, "c_gone", davOptions("https://"+server.Address()))
	wantQuestion(t, list(r, gone), second)
	_ = s.Delete(gone)
	c = wantQuestion(t, list(r, id), second)
	if c.OldFingerprint != testtls.Fingerprint(first) {
		t.Errorf("the yes was for %q", c.OldFingerprint)
	}
	time.Sleep(time.Until(c.ExpiresAt))
	wantCode(t, r.Answer(t.Context(), c.ID, true), wire.CodeNotFound)
	if again := wantQuestion(t, list(r, id), second); again.ID == c.ID {
		t.Error("the question of before lives on")
	}
	if n := len(r.certificates.open); n != 1 { // or they would pile up, also those of connections that are deleted
		t.Errorf("%d questions are kept", n)
	}
	if got := server.Received(); got != "" {
		t.Errorf("the server has got %q", got)
	}
}

// Where there is no question, the error says what has happened and what helps.
func TestErrorsWithoutAQuestion(t *testing.T) {
	r, s := testRuntime(t, nil)
	trusted := known
	server := testtls.NewFront(t, testtls.Certificate(t, trusted, nil), startDAV(t))
	id := s.add("c_1", "s3", s3Options("https://"+server.Address()))
	shown, err := x509.ParseCertificate(testtls.Certificate(t, unknown, nil).Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	refused := func(address string) error {
		err := error(&tls.CertificateVerificationError{UnverifiedCertificates: []*x509.Certificate{shown}, Err: x509.UnknownAuthorityError{Cert: shown}})
		if address != "" {
			err = &url.Error{Op: "Get", URL: "https://" + address + "/x", Err: err}
		}
		return fmt.Errorf("listing failed: %w", err)
	}
	o := &opening{id: id}
	o.addTLSServers(tlsServers("s3", id, configmap.Simple(s3Options("https://"+server.Address()))))
	page := s.add("c_dav", "webdav", davOptions("https://"+server.Address()))
	atHome := &opening{id: page}
	atHome.addTLSServers(tlsServers("webdav", page, configmap.Simple(davOptions("https://"+server.Address()))))
	throughProxy := &opening{id: id}
	throughProxy.addTLSServers([]tlsServer{{connection: id, address: "nas.example:443", host: "nas.example", proxyOfThisSystem: "proxy.example:3128"}})
	for name, test := range map[string]struct {
		err    error
		of     *opening
		texts  []string
		noText string
	}{
		"for a moment only":                   {refused(server.Address()), o, []string{"a moment ago, " + server.Address() + " has shown", "between you and the server"}, "exception"},
		"for a moment, and nobody says where": {refused(""), o, []string{"a moment ago, the server has shown"}, "exception"},
		"only the text is left":               {errors.New(refused(server.Address()).Error()), o, []string{"a moment ago, the server has shown"}, "exception"},
		"a bucket in the name":                {refused("bucket." + server.Address()), o, []string{"force_path_style", "“Home of somebody” has signed it"}, "sent filebridge on"},
		"another server":                      {refused("elsewhere.example"), o, []string{"sent filebridge on to another one, elsewhere.example:443", "enter its address"}, "force_path_style"},
		"no bucket but a name below it":       {refused("www." + server.Address()), atHome, []string{"sent filebridge on to another one, www." + server.Address()}, "bucket"},
		"over a proxy":                        {refused("nas.example"), throughProxy, []string{"over the proxy proxy.example:3128", "NO_PROXY"}, "a moment ago"},
		"a service":                           {refused("api.example"), &opening{id: id}, []string{"for this kind of connection", "Let's Encrypt", "not for api.example"}, "a moment ago"},
	} {
		t.Run(name, func(t *testing.T) {
			e := wantCode(t, r.aboutCertificate(t.Context(), test.err, []*opening{test.of}), wire.CodeRemoteUnreachable)
			for _, text := range test.texts {
				if !strings.Contains(e.Message, text) {
					t.Errorf("%q is missing in: %s", text, e.Message)
				}
			}
			if strings.Contains(e.Message, test.noText) {
				t.Errorf("%q is in: %s", test.noText, e.Message)
			}
		})
	}
	// In a copy from a service to a server at home, the service can be the one. Nobody has sent filebridge on then.
	e := wantCode(t, r.aboutCertificate(t.Context(), refused("api.example"), []*opening{{id: s.add("c_service", "qingstor", nil)}, o}), wire.CodeRemoteUnreachable)
	if strings.Contains(e.Message, "sent filebridge on") || !strings.Contains(e.Message, "does not trust the certificate of api.example:443") {
		t.Error(e)
	}
	e = wantCode(t, r.aboutCertificate(t.Context(), refused("elsewhere.example"), []*opening{{id: wire.LocalID}, o}), wire.CodeRemoteUnreachable)
	if !strings.Contains(e.Message, "sent filebridge on to another one, elsewhere.example:443") {
		t.Error(e)
	}
	for _, other := range []error{nil, io.EOF, errors.New("x509: decryption password incorrect"), wire.Errorf(wire.CodeTrustRequired, "tls: failed to verify certificate: x")} {
		if err := r.aboutCertificate(t.Context(), other, []*opening{o}); err != nil {
			t.Errorf("%v: %v", other, err)
		}
	}
	// A server that takes no more connections: what it has shown before is the question.
	silent := listen(t)
	address := silent.Addr().String()
	_ = silent.Close()
	gone := &opening{id: id}
	gone.addTLSServers(tlsServers("s3", id, configmap.Simple(s3Options("https://"+address))))
	for _, err := range []error{refused(address), refused("")} {
		if c := wantChallenge(t, r.aboutCertificate(t.Context(), err, []*opening{gone})); c.Fingerprint == "" || c.Address != address {
			t.Errorf("%+v", c)
		}
	}
	// With another one in the same step, nobody can say whose it was.
	e = wantCode(t, r.aboutCertificate(t.Context(), refused(""), []*opening{gone, o}), wire.CodeRemoteUnreachable)
	if e.Details != nil || !strings.Contains(e.Message, "could not get there once more") {
		t.Errorf("%v %+v", e, e.Details)
	}
}

// A server that is reached with TLS can send us on to an address without it, by a mistake or because somebody has taken it over. Whoever listens
// on the way would hear the password and the files then, so nothing goes there.
func TestNobodyIsSentOutOfTLS(t *testing.T) {
	r, s := testRuntime(t, nil)
	shown := testtls.Certificate(t, nil, nil)
	for _, typ := range []string{"webdav", "http", "s3"} {
		t.Run(typ, func(t *testing.T) {
			var mu sync.Mutex
			var heard []string
			open := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				heard = append(heard, r.Method+" "+r.URL.String())
			}))
			t.Cleanup(open.Close)
			sendsOn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, open.URL+r.URL.String(), http.StatusTemporaryRedirect)
			}))
			t.Cleanup(sendsOn.Close)
			server := testtls.NewFront(t, shown, hostOf(sendsOn))
			address := "https://" + server.Address()
			options := map[string]map[string]string{"webdav": davOptions(address), "http": {"url": address}, "s3": s3Options(address)}[typ]
			id := tlsKind{typ: typ, root: map[string]string{"s3": s3test.Bucket}[typ]}.connect(s, "c_"+typ, options)
			sayYes(t, r, wantQuestion(t, list(r, id), shown))
			wantCode(t, list(r, id), wire.CodeRemoteError)
			err := r.Use(t.Context(), []string{id}, func(ctx context.Context, b []*Backend) error {
				f := b[0].Fs
				if _, err := f.NewObject(ctx, "a.txt"); err == nil {
					t.Error("there is a file")
				}
				if _, err := f.Put(ctx, strings.NewReader("hello"), object.NewStaticObjectInfo("new.txt", time.Now(), 5, true, nil, f)); err == nil {
					t.Error("a file was sent")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(heard) > 0 {
				t.Errorf("without encryption, somebody has heard %q", heard)
			}
			if server.Received() == "" {
				t.Error("the server of the connection was not asked")
			}
		})
	}
}
