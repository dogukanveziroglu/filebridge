package share

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/redact"
	"github.com/dogukanveziroglu/filebridge/internal/s3test"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

// These tests use a server that asks for no key. internal/acceptance has one that checks the signature.

var (
	runtime     *rcl.Runtime
	connections = store.NewMemory()
	log         safeLog
)

type safeLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *safeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func TestMain(m *testing.M) { os.Exit(run(m)) }

func run(m *testing.M) int {
	folder, err := os.MkdirTemp("", "filebridge-share-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(folder)
	if err := os.Setenv("HOME", folder); err != nil { // so nobody finds the keys of a user
		panic(err)
	}
	redactor := redact.New()
	runtime, err = rcl.Start(rcl.Config{ConfigDir: folder, CacheDir: folder, Store: connections, Redactor: redactor,
		Logger: slog.New(redactor.Handler(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))})
	if err != nil {
		panic(err)
	}
	code := m.Run()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := runtime.Close(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "Close:", err)
		code = 1
	}
	return code
}

// connect adds a connection to the bucket of a server. An empty option is left out.
func connect(t *testing.T, server *s3test.Server, options map[string]string) func(path string) wire.Location {
	t.Helper()
	all := server.Options()
	maps.Copy(all, options)
	maps.DeleteFunc(all, func(_, value string) bool { return value == "" })
	id := fmt.Sprintf("c_%d", len(must(connections.Connections())))
	if err := connections.Add(store.Connection{ID: id, Label: id, Type: "s3", Root: s3test.Bucket, Options: all}); err != nil {
		t.Fatal(err)
	}
	return func(path string) wire.Location { return wire.Location{Connection: id, Path: path} }
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func wish(length time.Duration) wire.NewLink {
	return wire.NewLink{Kind: wire.File, Opens: wire.OpensAnyone, Ends: new(time.Now().Add(length))}
}

// Whoever has the address gets the file with nothing else, for each name that an address can get wrong.
func TestLink(t *testing.T) {
	server := s3test.Start(t)
	at := connect(t, server, nil)
	var opened []*http.Request
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "GetObject" {
			opened = append(opened, r.HTTP)
		}
		return s3test.None
	})
	for _, name := range []string{"report.pdf", "a b+c%41.txt", "Ağrı Dağı/ş.pdf", "ü/ñ?x=1&y#z", "<&>\"'", "line␊break"} {
		key := strings.ReplaceAll(name, "␊", "\n")
		server.Put(key, "this is "+name)
		opened = nil
		made, err := New(runtime).Make(t.Context(), at(name), wish(time.Hour))
		if err != nil {
			t.Errorf("%q: %v", name, err)
			continue
		}
		if len(opened) != 1 || opened[0].Header.Get("Authorization") != "" || opened[0].Header.Get("Range") != "bytes=0-0" {
			t.Errorf("%q: the link was tried out with %+v", name, opened)
		}
		if left := time.Until(*made.Ends); left > time.Hour || left < time.Hour-time.Minute {
			t.Errorf("%q: the link works for %v", name, left)
		}
		answer, err := http.Get(made.Address)
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(answer.Body)
		answer.Body.Close()
		if err != nil || answer.StatusCode != http.StatusOK || string(content) != "this is "+name {
			t.Errorf("%q: got %s %q, %v", name, answer.Status, content, err)
		}
		if want := []string{"This link only works on this computer."}; fmt.Sprint(made.Warnings) != fmt.Sprint(want) {
			t.Errorf("%q: the warnings are %q", name, made.Warnings)
		}
	}
	if strings.Contains(log.String(), "X-Amz-Signature=") {
		t.Error("the log has the address of a link")
	}
}

// An empty file has no first byte, and Amazon says so with an error. It has looked at the signature by then.
func TestLinkToAnEmptyFile(t *testing.T) {
	server := s3test.Start(t)
	server.Put("empty", "")
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			_, _ = w.Write([]byte("<Error><Code>InvalidRange</Code></Error>"))
			return
		}
		server.ServeHTTP(w, r)
	}))
	t.Cleanup(own.Close)
	at := connect(t, server, map[string]string{"endpoint": own.URL})
	if _, err := New(runtime).Make(t.Context(), at("empty"), wish(time.Hour)); err != nil {
		t.Error(err)
	}
	// Of a file that is not empty, nobody has seen anything then.
	server.Put("a", "a")
	made, err := New(runtime).Make(t.Context(), at("a"), wish(time.Hour))
	if wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), "nothing is shared") || made.Address != "" {
		t.Errorf("a file that is not empty: got %+v, %v", made, err)
	}
}

func TestOffer(t *testing.T) {
	server := s3test.Start(t)
	server.Put("docs/a.txt", "a")
	server.Put("folder/", "")
	plain := connect(t, server, nil)
	offer, err := New(runtime).Offer(t.Context(), plain("docs/a.txt"), "")
	if err != nil || offer.Refused != nil || offer.Longest != 604800 || !offer.MustEnd || offer.Removable || offer.KeyEnds || offer.Pays || len(offer.Opens) != 1 || offer.Opens[0] != wire.OpensAnyone {
		t.Errorf("got %+v, %v", offer, err)
	}
	for name, test := range map[string]struct {
		options map[string]string
		path    string
		kind    wire.EntryKind
		refused string // a part of the text
		code    wire.Code
	}{
		"a folder":                {nil, "docs", wire.Folder, `share the files in "docs" one by one`, ""},
		"the marker of a folder":  {map[string]string{"provider": "AWS"}, "folder/", "", "no links to folders", ""},
		"nothing":                 {nil, "docs/b.txt", wire.File, "", wire.CodePathNotFound},
		"a folder nobody named":   {nil, "docs", "", "", wire.CodePathNotFound},
		"a key of the customer":   {map[string]string{"sse_customer_algorithm": "AES256", "sse_customer_key": "0123456789abcdef0123456789abcdef"}, "docs/a.txt", "", "a key of your own", ""},
		"old versions as files":   {map[string]string{"versions": "true"}, "docs/a.txt", "", "the option versions", ""},
		"nobody has given a key":  {map[string]string{"access_key_id": "", "secret_access_key": ""}, "docs/a.txt", "", "", wire.CodeNotSupported},
		"a path that leads above": {nil, "../a", "", "", wire.CodeBadRequest},
	} {
		at := plain
		if test.options != nil {
			at = connect(t, server, test.options)
		}
		offer, err := New(runtime).Offer(t.Context(), at(test.path), test.kind)
		switch {
		case test.code != "":
			if wire.CodeOf(err) != test.code {
				t.Errorf("%s: got %+v, %v, want %s", name, offer, err, test.code)
			}
		case err != nil || offer.Refused == nil || offer.Refused.Code != wire.CodeNotSupported || !strings.Contains(offer.Refused.Message, test.refused):
			t.Errorf("%s: got %+v, %+v, %v", name, offer, offer.Refused, err)
		}
	}
}

// A link ends with the key that has signed it.
func TestTemporaryKeys(t *testing.T) {
	server := s3test.Start(t)
	server.Put("a", "a")
	at := connect(t, server, map[string]string{"session_token": "a-token"})
	if offer, err := New(runtime).Offer(t.Context(), at("a"), wire.File); err != nil || !offer.KeyEnds || offer.Longest != 604800 {
		t.Errorf("nobody knows when the key ends: got %+v, %v", offer, err)
	}
	for left, want := range map[time.Duration]int64{3*time.Hour + 500*time.Millisecond: 3 * 3600, 30 * 24 * time.Hour: 604800, 0: 1, -time.Hour: 1} {
		seconds, isUnknown := lifeOf(aws.Credentials{SessionToken: "a-token", CanExpire: true, Expires: time.Now().Add(left)})
		if seconds != want || isUnknown {
			t.Errorf("a key that ends in %v: got %d seconds, %v", left, seconds, isUnknown)
		}
	}
}

// If the service does not open the file through the link, nobody gets it, and no error has the address.
func TestLinkThatDoesNotOpen(t *testing.T) {
	server := s3test.Start(t)
	server.Put("docs/report.pdf", "a")
	at := connect(t, server, nil)
	for fault, want := range map[s3test.Fault]struct {
		code wire.Code
		text string
	}{
		s3test.Denied: {wire.CodeRemoteDenied, `the service does not open "report.pdf" through a link, so nothing is shared: the server says "the server of the test says AccessDenied" (AccessDenied)`},
		s3test.Busy:   {wire.CodeRemoteUnreachable, "(SlowDown)"},
		s3test.Broken: {wire.CodeRemoteUnreachable, "(InternalError)"},
		s3test.Lost:   {wire.CodeRemoteUnreachable, "nothing is shared, because the service does not answer: it has closed the connection before the end of its answer"},
	} {
		server.Fail(func(r s3test.Request) s3test.Fault {
			if r.Operation == "GetObject" {
				return fault
			}
			return s3test.None
		})
		made, err := New(runtime).Make(t.Context(), at("docs/report.pdf"), wish(time.Hour))
		if wire.CodeOf(err) != want.code || !strings.Contains(fmt.Sprint(err), want.text) || strings.Contains(fmt.Sprint(err), "Signature") || made.Address != "" {
			t.Errorf("%d: got %+v, %v, want %s", fault, made, err, want.code)
		}
	}
	// The user goes while the service is silent.
	ctx, cancel := context.WithCancel(t.Context())
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "GetObject" {
			cancel()
			return s3test.Hangs
		}
		return s3test.None
	})
	if made, err := New(runtime).Make(ctx, at("docs/report.pdf"), wish(time.Hour)); err == nil || made.Address != "" || strings.Contains(err.Error(), "Signature") {
		t.Errorf("got %+v, %v", made, err)
	}
	server.Fail(nil)
	if _, err := New(runtime).Make(t.Context(), at("docs/report.pdf"), wish(time.Second)); wire.CodeOf(err) != wire.CodeBadRequest {
		t.Errorf("a link for no time: %v", err)
	}
	if strings.Contains(log.String(), "X-Amz-Signature=") {
		t.Error("the log has the address of a link")
	}
}

// The server says yes, and then it cannot read the file. Whoever has the link would get nothing.
func TestLinkThatEndsAtOnce(t *testing.T) {
	server := s3test.Start(t)
	server.Put("a", "a")
	own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("X-Amz-Signature") {
			w.Header().Set("Content-Length", "1")
			w.Header().Set("Content-Range", "bytes 0-0/1")
			w.WriteHeader(http.StatusPartialContent)
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}
		server.ServeHTTP(w, r)
	}))
	t.Cleanup(own.Close)
	made, err := New(runtime).Make(t.Context(), connect(t, server, map[string]string{"endpoint": own.URL})("a"), wish(time.Hour))
	if wire.CodeOf(err) != wire.CodeRemoteUnreachable || !strings.Contains(err.Error(), "nothing is shared, because the service does not answer") || made.Address != "" {
		t.Errorf("got %+v, %v", made, err)
	}
	// Or it does not say how much there is, so that its end looks like that of an empty file.
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.Query().Has("X-Amz-Signature") {
			server.ServeHTTP(w, r)
			return
		}
		w.Header().Set("ETag", server.Versions()["a"][0].ETag)
		_ = http.NewResponseController(w).Flush() // so that nobody can write a length any more
	}))
	t.Cleanup(silent.Close)
	made, err = New(runtime).Make(t.Context(), connect(t, server, map[string]string{"endpoint": silent.URL})("a"), wish(time.Hour))
	if wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), "nothing is shared") || made.Address != "" {
		t.Errorf("without a size: got %+v, %v", made, err)
	}
}

// changed is an answer with another value of a header.
type changed struct {
	http.ResponseWriter
	header, value string
}

func (c *changed) WriteHeader(status int) {
	c.Header().Set(c.header, c.value)
	c.ResponseWriter.WriteHeader(status)
}

// A proxy lets those through who have the key, and leads all others to a page for signing in. That page is not the file, also if it is one
// with an ETag of its own.
func TestLinkToAnotherPage(t *testing.T) {
	server := s3test.Start(t)
	server.Put("docs/report.pdf", "a")
	page := func(etag string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if etag != "" {
				w.Header().Set("ETag", etag)
			}
			fmt.Fprint(w, "<html>Sign in</html>")
		}
	}
	signIn := httptest.NewServer(page(""))
	t.Cleanup(signIn.Close)
	open := func(link http.HandlerFunc) error {
		t.Helper()
		own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Has("X-Amz-Signature") {
				link(w, r)
				return
			}
			server.ServeHTTP(w, r)
		}))
		t.Cleanup(own.Close)
		made, err := New(runtime).Make(t.Context(), connect(t, server, map[string]string{"endpoint": own.URL})("docs/report.pdf"), wish(time.Hour))
		if (err == nil) != (made.Address != "") {
			t.Errorf("got %+v, %v", made, err)
		}
		return err
	}
	other := func(header, value string) http.HandlerFunc { // like the file, but for one thing
		return func(w http.ResponseWriter, r *http.Request) {
			server.ServeHTTP(&changed{ResponseWriter: w, header: header, value: value}, r)
		}
	}
	refused := func(name string, link http.HandlerFunc) {
		t.Helper()
		if err := open(link); wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), `something else than "report.pdf"`) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	redirect := func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, signIn.URL, http.StatusFound) }
	refused("another server", redirect)
	refused("no ETag", page(""))
	refused("its own ETag", page(`"5f2c-61d3"`))

	// Without ETags, the size and the time tell them apart.
	server.Set(func(s *s3test.Switches) { s.NoETags = true })
	if err := open(server.ServeHTTP); err != nil {
		t.Errorf("a service without ETags: %v", err)
	}
	whole := func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("Range")
		server.ServeHTTP(w, r)
	}
	if err := open(whole); err != nil {
		t.Errorf("a service without ETags that sends the whole file: %v", err)
	}
	refused("another server than one without ETags", redirect)
	refused("a page of a service without ETags", page(""))
	refused("an ETag that the file does not have", page(`"5f2c-61d3"`))
	refused("another size", other("Content-Range", "bytes 0-0/20"))
	refused("a size that nobody knows", other("Content-Range", "bytes 0-0/*"))
	refused("another time", other("Last-Modified", "Sun, 17 May 2020 10:30:00 GMT"))
	refused("no time", other("Last-Modified", ""))
	// Without an answer about the file, nobody knows what the link has shown.
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation == "HeadObject" {
			return s3test.Denied
		}
		return s3test.None
	})
	if err := open(server.ServeHTTP); wire.CodeOf(err) != wire.CodeRemoteDenied || !strings.Contains(err.Error(), "nothing is shared") {
		t.Errorf("nobody can look at the file: %v", err)
	}
}

// Some buckets open a file only if the one who asks says that he pays. The one with the link cannot know that, so the address says it.
func TestRequesterPays(t *testing.T) {
	server := s3test.Start(t)
	server.Put("a", "a")
	server.Fail(func(r s3test.Request) s3test.Fault {
		if r.Operation != "ListObjectsV2" && r.HTTP.Header.Get("X-Amz-Request-Payer") == "" && r.HTTP.URL.Query().Get("x-amz-request-payer") != "requester" {
			return s3test.Denied
		}
		return s3test.None
	})
	made, err := New(runtime).Make(t.Context(), connect(t, server, map[string]string{"requester_pays": "true"})("a"), wish(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := http.Get(made.Address)
	if err != nil {
		t.Fatal(err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		t.Errorf("the link gives %s", answer.Status)
	}
}

// The key of a role comes from a service. If that is out of reach, no other password helps, and it can work later.
func TestKeyOfARoleIsOutOfReach(t *testing.T) {
	at := connect(t, s3test.Start(t), nil)
	for cause, want := range map[error]wire.Code{
		&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}: wire.CodeRemoteUnreachable,
		context.DeadlineExceeded: wire.CodeRemoteTimeout,
		&smithy.GenericAPIError{Code: "InvalidClientTokenId", Message: "The key is not valid."}: wire.CodeRemoteAuthFailed,
	} {
		o := object{S3: &rcl.S3{Client: s3.New(s3.Options{Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{}, cause
		})})}}
		err := runtime.UseSoon(t.Context(), at("").Connection, func(ctx context.Context, _ *rcl.Backend) error {
			_, err := o.keys(ctx)
			return err
		})
		if wire.CodeOf(err) != want || !strings.Contains(err.Error(), "nobody can read the access key of this connection: ") {
			t.Errorf("%v: got %v, want %s", cause, err, want)
		}
	}
}

// A server repeats the whole address in its answer. The link can still work later, so nobody may find it in an error.
func TestServerRepeatsTheAddress(t *testing.T) {
	server := s3test.Start(t)
	server.Put("a", "a")
	for name, answer := range map[string]func(w http.ResponseWriter, address string){
		"in a refusal": func(w http.ResponseWriter, address string) {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, "<Error><Code>SlowDown</Code><Message>too many requests for %s</Message></Error>", html.EscapeString(address))
		},
		"as another address": func(w http.ResponseWriter, address string) {
			w.Header().Set("Location", "http://[wrong"+address)
			w.WriteHeader(http.StatusTemporaryRedirect)
		},
	} {
		asked := 0
		own := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Query().Has("X-Amz-Signature") {
				asked++
				answer(w, r.URL.String())
				return
			}
			server.ServeHTTP(w, r)
		}))
		t.Cleanup(own.Close)
		_, err := New(runtime).Make(t.Context(), connect(t, server, map[string]string{"endpoint": own.URL})("a"), wish(time.Hour))
		if err == nil || wire.CodeOf(err) == wire.CodeInternal || strings.Contains(err.Error(), "X-Amz") || !strings.Contains(err.Error(), "nothing is shared") || asked == 0 {
			t.Errorf("%s: got %v after %d requests", name, err, asked)
		}
	}
	if strings.Contains(log.String(), "X-Amz-Signature=") {
		t.Error("the log has the address of a link")
	}
}

func TestWhoCanReachTheServer(t *testing.T) {
	const here, inside = "This link only works on this computer.", "This link only works inside of your network."
	for endpoint, want := range map[string]string{
		"": "", "https://s3.example.com": "", "https://198.51.100.7:9000": "", "https://100.128.0.1": "", "https://internal.example.com": "",
		"http://localhost:9000": here, "http://127.0.0.1:9000": here, "https://S3.localhost": here, "https://[::1]:9000": here,
		"https://nas:9000": inside, "https://nas.local": inside, "https://10.1.2.3": inside, "https://[fd00::1]": inside,
		"https://100.64.0.1:9000": inside, "https://minio.LAN": inside, "https://minio.internal": inside, "https://minio.home.arpa:9000": inside,
	} {
		at := connect(t, s3test.Start(t), map[string]string{"endpoint": endpoint, "provider": map[bool]string{true: "AWS", false: "Minio"}[endpoint == ""]})
		if err := runtime.UseSoon(t.Context(), at("").Connection, func(_ context.Context, b *rcl.Backend) error {
			o, err := objectAt(b, "a")
			if err != nil {
				return err
			}
			if got := strings.Join(o.warnings(), " "); got != want || o.isInside() != (want != "") {
				t.Errorf("%q: the warnings are %q, and it is inside: %v; want %q", endpoint, got, o.isInside(), want)
			}
			return nil
		}); err != nil {
			t.Errorf("%q: %v", endpoint, err)
		}
	}
	// So far no connection can have such a server.
	open := object{S3: &rcl.S3{Endpoint: "http://nas:9000"}}
	if got, want := strings.Join(open.warnings(), " "), inside+" Everybody on the way can read the file."; got != want {
		t.Errorf("without encryption, the warnings are %q, want %q", got, want)
	}
}
