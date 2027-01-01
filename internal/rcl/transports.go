package rcl

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/dogukanveziroglu/filebridge/internal/certificate"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/Azure/go-ntlmssp"
	httpbackend "github.com/rclone/rclone/backend/http"
	"github.com/rclone/rclone/backend/s3"
	"github.com/rclone/rclone/backend/webdav"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fshttp"
)

// This file brings the certificates that a user has accepted for a connection to the transport of that connection, and to no other one.
//
// rclone has no option for that. no_check_certificate would take every certificate, and ca_cert every one that the accepted one has signed, for
// every name, and none that has run out or is for another name. So a transport gets our own check, which compares the whole certificate and does
// the usual one for every other. There are two kinds of backends:
//
//   - FTP, Swift, Azure and Proton Drive take the transport that rclone shares between all connections. Each of them gets one of its own,
//     also without an accepted certificate, see withOwnTransport.
//   - All others make one for themselves. Of these, WebDAV, HTTP and S3 are opened without a request, and then their transport is changed,
//     see openWith. An S3 server at an address of its own is always opened in this way: the library would try a refused certificate for ten
//     seconds before anybody hears of it. So is WebDAV below a folder, because the answer to the first question needs a limit, see findIn.

// accepts are the certificates that a transport takes besides those that this computer trusts.
type accepts struct {
	server       tlsServer // of FTP
	certificates []store.Certificate
}

// replaceCheck puts check in place of the one of the TLS library. This is the only place in filebridge where that one is switched off, so
// check has to do everything that it does, or refuse. It is called for each connection, also for one that goes on with an older session.
func replaceCheck(config *tls.Config, check func(tls.ConnectionState) error) {
	config.InsecureSkipVerify = true
	config.VerifyConnection = check
}

// accept makes a configuration take one more certificate from a host than those that this computer trusts.
func accept(config *tls.Config, host string, accepted store.Certificate) {
	replaceCheck(config, func(state tls.ConnectionState) error {
		// First what costs nothing: Windows and macOS can go to the internet for their check, for each connection, and be slow without it.
		if len(state.PeerCertificates) > 0 && slices.Equal(state.PeerCertificates[0].Raw, accepted.Content) {
			return nil
		}
		err := certificate.Check(state.PeerCertificates, host)
		if err == nil {
			return nil
		}
		return &tls.CertificateVerificationError{UnverifiedCertificates: state.PeerCertificates, Err: err}
	})
}

// seenAt keeps the certificates that this computer has trusted while a backend was opened. It is for FTP and Swift, whose answers nobody sees.
type seenAt struct {
	mu    sync.Mutex
	shown []*x509.Certificate
}

// watch adds that to the check of the TLS library, which stays as it is: this is called after it, and only if it has found nothing.
func (s *seenAt) watch(config *tls.Config) {
	config.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.VerifiedChains) > 0 {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.shown = append(s.shown[:min(len(s.shown), 3)], state.PeerCertificates[0]) // a pool makes many connections
		}
		return nil
	}
}

// at returns the one of a server, or nil. After the opening of a backend, that server has also proved that it has the key.
func (s *seenAt) at(server tlsServer) *x509.Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, shown := range s.shown {
		if shown.VerifyHostname(server.host) == nil {
			return shown
		}
	}
	return nil
}

// seesTrust notes which servers of a connection this computer trusts, from their answers.
type seesTrust struct {
	next    http.RoundTripper
	servers []tlsServer
	trusts  func(server tlsServer, shown *x509.Certificate)
}

func (t seesTrust) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 { // there is none if only our own check has taken it
		return resp, err
	}
	at, _ := httpsPlace(req.URL)
	for _, server := range t.servers {
		if server.address == at {
			t.trusts(server, resp.TLS.PeerCertificates[0])
		}
	}
	return resp, nil
}

// watchTrust lets an open backend note that.
func (c *certificates) watchTrust(f fs.Fs, servers []tlsServer) {
	var client *http.Client
	switch f := f.(type) {
	case *webdav.Fs:
		client = httpClient(f, "srv", "c")
	case *httpbackend.Fs:
		client = httpClient(f, "httpClient")
	case *s3.Fs:
		client = httpClient(f, "srv")
	}
	if client != nil && len(servers) > 0 { // watchLists says if rclone hides it
		client.Transport = seesTrust{client.Transport, servers, c.trusts}
	}
}

// put changes a transport that nobody has used yet.
func (a accepts) put(t *http.Transport) {
	if len(a.certificates) == 0 {
		return
	}
	if a.server.way != nil { // rclone takes only the configuration, for the server of the connection and its lists and files
		if accepted, found := at(a.certificates, a.server.address); found {
			accept(t.TLSClientConfig, a.server.host, accepted)
		}
		return
	}
	// Not in the configuration, because the check would not know to which address the connection leads. That can also be another one, to
	// which the server sends us on. The library uses this function only without a proxy.
	t.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		conn, err := t.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		config := t.TLSClientConfig.Clone()
		config.ServerName = host
		if accepted, found := at(a.certificates, strings.ToLower(address)); found {
			accept(config, host, accepted)
		}
		if t.TLSHandshakeTimeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, t.TLSHandshakeTimeout)
			defer cancel()
		}
		secure := tls.Client(conn, config)
		if err := secure.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return secure, nil
	}
}

// sharesTransport are the providers whose backends take the transport of fshttp.NewTransport. TestWhoSharesTheTransport compares them with
// the source of rclone.
var sharesTransport = []string{"azureblob", "azurefiles", "ftp", "protondrive", "swift"}

// sharedTransport is what fshttp.NewTransport has made and gives everybody.
//
//go:linkname sharedTransport github.com/rclone/rclone/fs/fshttp.transport
var sharedTransport *fshttp.Transport

// taking is held while a backend takes the shared transport.
var taking sync.Mutex

// withOwnTransport runs open, which opens a backend of sharesTransport, so that fshttp.NewTransport makes a new transport for it. change
// changes that before anybody uses it. Nobody else ever gets the same one.
//
// An opening can take minutes, and the others must not wait for its server. So this one gives the turn away as soon as the backend has its
// transport: when it asks the context for something for the first time after that, which every backend does before it connects.
func withOwnTransport(ctx context.Context, change func(*http.Transport), open func(ctx context.Context) error) error {
	taking.Lock()
	fshttp.ResetTransport()
	turn := &turn{Context: ctx, before: sharedTransport, change: change}
	defer turn.look(true)
	return open(turn)
}

// turn is the context of a backend that takes the shared transport.
type turn struct {
	context.Context
	before *fshttp.Transport
	change func(*http.Transport)
	isOver atomic.Bool
}

func (t *turn) look(isEnd bool) {
	// Only the goroutine that opens the backend comes here before its turn is over, and that has made the transport.
	if t.isOver.Load() || sharedTransport == t.before && !isEnd || !t.isOver.CompareAndSwap(false, true) {
		return
	}
	if sharedTransport != t.before {
		t.change(sharedTransport.Transport)
	}
	// Whoever comes without a turn gets a strict one that no connection has.
	fshttp.ResetTransport()
	fshttp.NewTransport(context.Background())
	taking.Unlock()
}

func (t *turn) Value(key any) any {
	t.look(false)
	return t.Context.Value(key)
}

func (t *turn) Done() <-chan struct{} {
	t.look(false)
	return t.Context.Done()
}

func (t *turn) Err() error {
	t.look(false)
	return t.Context.Err()
}

func (t *turn) Deadline() (time.Time, bool) {
	t.look(false)
	return t.Context.Deadline()
}

// openWith opens a backend that makes a transport for itself, and changes that before the first request. A slash at the end of the root says that
// it is a folder, and then the backend asks nothing while it is opened. So this asks here whether it is a file.
func (a accepts) openWith(ctx context.Context, provider, root string, open func(root string) (fs.Fs, error)) (fs.Fs, error) {
	folder := func(root string) (fs.Fs, error) {
		if root != "" {
			root += "/"
		}
		f, err := open(root)
		if err != nil {
			return nil, err
		}
		return f, a.putInto(f)
	}
	at := strings.Trim(root, "/")
	f, err := folder(at)
	if err != nil || at == "" || strings.HasSuffix(root, "/") || provider == "http" { // a web page does not say what it is
		return f, err
	}
	above, name := path.Split(at)
	if provider == "s3" && above == "" { // a bucket
		return f, nil
	}
	parent, err := folder(strings.Trim(above, "/"))
	if err != nil {
		return nil, err
	}
	switch _, err := findIn(ctx, parent, name); {
	case err == nil:
		return parent, fs.ErrorIsFile
	case provider == "s3", errors.Is(err, fs.ErrorObjectNotFound), errors.Is(err, fs.ErrorIsDir):
		return f, nil // without an answer, rclone would call it a file in S3 if it cannot list it either; the first use says what is wrong
	default:
		return nil, err
	}
}

// putInto is put for the transports of an open backend.
func (a accepts) putInto(f fs.Fs) error {
	var clients []*http.Client
	switch f := f.(type) {
	case *webdav.Fs:
		clients = append(clients, httpClient(f, "srv", "c"))
	case *httpbackend.Fs:
		clients = append(clients, httpClient(f, "httpClient"))
	case *s3.Fs:
		clients = append(clients, httpClient(f, "srv"), httpClient(f, "srvRest", "c"))
	}
	if len(clients) == 0 || slices.Contains(clients, nil) {
		return errHiddenTransport
	}
	for _, client := range clients {
		t := transportIn(client.Transport)
		if t == nil {
			return errHiddenTransport
		}
		a.put(t)
		if _, isStore := f.(*s3.Fs); isStore {
			client.Transport = refusesForGood{client.Transport}
		}
	}
	return nil
}

// refusesForGood keeps the S3 library from trying a certificate that was refused, or that nobody can read, again and again.
type refusesForGood struct{ http.RoundTripper }

func (t refusesForGood) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if errors.As(err, new(*tls.CertificateVerificationError)) || isUnreadable(err) {
		err = final{err}
	}
	return resp, err
}

var errHiddenTransport = wire.Errorf(wire.CodeInternal, "this rclone version hides how it connects, so the certificate that you have accepted cannot be used")

// transportIn returns the transport of a client that rclone has made, or nil.
func transportIn(next http.RoundTripper) *http.Transport {
	switch next := next.(type) {
	case *fshttp.Transport:
		return next.Transport
	case ntlmssp.Negotiator:
		return transportIn(next.RoundTripper)
	}
	// WebDAV puts something of its own around the transport for the sign-in of Windows.
	value := reflect.ValueOf(next)
	if value.Kind() != reflect.Pointer || value.Elem().Kind() != reflect.Struct {
		return nil
	}
	below := value.Elem().FieldByName("rt")
	if !below.IsValid() || below.Type() != reflect.TypeFor[http.RoundTripper]() {
		return nil
	}
	return transportIn(*(*http.RoundTripper)(below.Addr().UnsafePointer()))
}
