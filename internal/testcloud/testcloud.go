// Package testcloud is a small fake of the online services behind the providers that sign in with OAuth. It is an HTTPS proxy
// on this computer with a certificate authority of its own. rclone has the addresses of the services in its source, such as
// graph.microsoft.com, and through the proxy they all lead here. No request leaves the computer. It is for tests only.
package testcloud

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Behaviour is what a test can change. The zero value is a cloud that works and a user who says yes.
type Behaviour struct {
	// Deny is the error that the page of the service sends back, because the user says no.
	Deny string
	// Rotate lets a refresh token work once, as at Box.
	Rotate bool
	// SameToken lets every sign-in give the same token, which has no end.
	SameToken bool
	// Withdrawn refuses every refresh token until somebody signs in again.
	Withdrawn bool
	// Refuse is the error with which the token server refuses everything, such as deleted_client, and Description what it
	// says about it.
	Refuse, Description string
	// ClientSecret, if set, is the only one with which the token server gives out a token.
	ClientSecret string
	// SignInPage and TokenServer, if set, are what Jottacloud says about its addresses.
	SignInPage, TokenServer string
	// Down lets the token server answer 503.
	Down bool
	// Hold, if set, keeps an answer of the token server back until it is closed.
	Hold chan struct{}
	// Redirect, if set, is where the token server sends its clients.
	Redirect string
	// NoSharedDrives empties the list of shared drives at Google, and NoSites every search for a site of SharePoint.
	NoSharedDrives, NoSites bool
}

// Cloud is the fake.
type Cloud struct {
	proxy, services *httptest.Server
	caFile          string
	ca              *x509.Certificate
	key             *ecdsa.PrivateKey

	mu         sync.Mutex // guards the rest
	now        Behaviour
	challenges map[string]string // of PKCE, by code
	refresh    string            // the refresh token that works
	access     map[string]bool   // the access tokens that work
	count      int
	searched   string // for a site of SharePoint, the last time
	requests   []string
	handlers   map[string]http.HandlerFunc // by host
	certs      map[string]*tls.Certificate // by host
}

// Start starts a cloud, which ends with the test.
func Start(t testing.TB) *Cloud {
	t.Helper()
	c := &Cloud{challenges: map[string]string{}, access: map[string]bool{}, certs: map[string]*tls.Certificate{}, handlers: map[string]http.HandlerFunc{}}
	if err := c.makeAuthority(filepath.Join(t.TempDir(), "ca.pem")); err != nil {
		t.Fatal(err)
	}
	c.services = httptest.NewUnstartedServer(http.HandlerFunc(c.serve))
	c.services.TLS = &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		return c.certificate(hello.ServerName)
	}}
	c.services.StartTLS()
	t.Cleanup(c.services.Close)
	c.proxy = httptest.NewServer(http.HandlerFunc(c.tunnel))
	t.Cleanup(c.proxy.Close)
	return c
}

// Proxy returns the address of the proxy.
func (c *Cloud) Proxy() string { return c.proxy.URL }

// CAFile returns the file with the certificate that a client has to trust.
func (c *Cloud) CAFile() string { return c.caFile }

// Env returns the variables that lead another process to the cloud. The last one is for macOS and Windows, where filebridge asks the system for
// its certificates otherwise.
func (c *Cloud) Env() []string {
	return []string{"HTTPS_PROXY=" + c.Proxy(), "SSL_CERT_FILE=" + c.caFile, "SSL_CERT_DIR=" + filepath.Dir(c.caFile), "GODEBUG=x509sslcertoverrideplatform=1"}
}

// Change changes how the cloud behaves from now on.
func (c *Cloud) Change(change func(*Behaviour)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(&c.now)
}

// Handle lets a test answer for a host by itself.
func (c *Cloud) Handle(host string, handler http.HandlerFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handlers[host] = handler
}

// Withdraw ends every sign-in so far, as a user can do on the pages of a service.
func (c *Cloud) Withdraw() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.access)
	c.refresh = ""
}

// Requests returns the requests since the last call, such as "GET graph.microsoft.com/v1.0/me/drive". Those without
// encryption, which the cloud refuses, begin with "unencrypted".
func (c *Cloud) Requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	requests := c.requests
	c.requests = nil
	return requests
}

// Searched returns what somebody has looked for at SharePoint, the last time.
func (c *Cloud) Searched() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.searched
}

// Token returns the value of the option "token" with a refresh token that works, or one that does not.
func (c *Cloud) Token(works, expired bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.count++
	token := map[string]any{
		"access_token": fmt.Sprintf("access-%d", c.count), "token_type": "Bearer",
		"refresh_token": fmt.Sprintf("refresh-%d", c.count), "expiry": time.Now().Add(time.Hour),
	}
	if expired {
		token["expiry"] = time.Now().Add(-time.Hour)
	}
	if works {
		c.refresh = token["refresh_token"].(string)
		c.access[token["access_token"].(string)] = !expired
	}
	text, _ := json.Marshal(token)
	return string(text)
}

// Visit opens an address in the browser of a user who signs in, and returns the page at which it ends.
func (c *Cloud) Visit(address string) (status int, page string, err error) {
	response, err := c.browser(nil).Get(address)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, string(body), err
}

// VisitElsewhere is Visit in a browser on another computer. It returns the address on this computer that this browser cannot
// open.
func (c *Cloud) VisitElsewhere(address string) (last string, err error) {
	errHere := errors.New("this address leads to the own computer")
	response, err := c.browser(func(r *http.Request, _ []*http.Request) error {
		if isHere(r.URL) {
			last = r.URL.String()
			return errHere
		}
		return nil
	}).Get(address)
	if errors.Is(err, errHere) {
		return last, nil
	}
	if err == nil {
		response.Body.Close()
		err = fmt.Errorf("the browser has ended at %s", response.Request.URL.Host)
	}
	return "", err
}

func (c *Cloud) browser(redirect func(*http.Request, []*http.Request) error) *http.Client {
	roots := x509.NewCertPool()
	roots.AddCert(c.ca)
	return &http.Client{CheckRedirect: redirect, Timeout: 20 * time.Second, Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		DisableKeepAlives: true,
		Proxy: func(r *http.Request) (*url.URL, error) {
			if isHere(r.URL) {
				return nil, nil
			}
			return url.Parse(c.Proxy())
		},
	}}
}

func isHere(u *url.URL) bool { return u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" }

// tunnel is the proxy. It leads every host to the same server.
func (c *Cloud) tunnel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		c.mu.Lock()
		c.requests = append(c.requests, "unencrypted "+r.Method+" "+r.URL.Host+r.URL.Path)
		c.mu.Unlock()
		http.Error(w, "this proxy is for https only", http.StatusBadRequest)
		return
	}
	server, err := net.Dial("tcp", c.services.Listener.Addr().String())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer server.Close()
	client, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
		return
	}
	go func() {
		defer server.Close()
		_, _ = io.Copy(server, client)
	}()
	_, _ = io.Copy(client, server)
}

func (c *Cloud) makeAuthority(file string) (err error) {
	if c.key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		return err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake cloud"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &c.key.PublicKey, c.key)
	if err != nil {
		return err
	}
	if c.ca, err = x509.ParseCertificate(der); err != nil {
		return err
	}
	c.caFile = file
	return os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
}

func (c *Cloud) certificate(host string) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if known := c.certs[host]; known != nil {
		return known, nil
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(int64(len(c.certs) + 2)), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, c.ca, &c.key.PublicKey, c.key)
	if err != nil {
		return nil, err
	}
	c.certs[host] = &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: c.key}
	return c.certs[host], nil
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

type object = map[string]any

func (c *Cloud) serve(w http.ResponseWriter, r *http.Request) {
	host, path := r.Host, r.URL.Path
	c.mu.Lock()
	handler := c.handlers[host]
	c.mu.Unlock()
	if handler != nil { // which reads the body itself
		handler(w, r)
		return
	}
	_ = r.ParseForm()
	c.mu.Lock()
	c.requests = append(c.requests, strings.TrimSpace(r.Method+" "+host+path+" "+r.Form.Get("grant_type")))
	_, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	knows, now := c.access[bearer], c.now
	c.mu.Unlock()
	switch {
	case host == "oauth.rclone.org": // the real one is a server of rclone, which sends the browser back
		http.Redirect(w, r, "http://127.0.0.1:53682/?"+r.URL.RawQuery, http.StatusFound)
	case strings.HasSuffix(path, "/openid-configuration"): // Jottacloud and its partners
		answer(w, http.StatusOK, object{
			"authorization_endpoint": cmp.Or(now.SignInPage, "https://"+host+"/auth"), "token_endpoint": cmp.Or(now.TokenServer, "https://"+host+"/token"),
		})
	case r.Method == http.MethodGet && r.Form.Get("response_type") == "code":
		c.signInPage(w, r)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "token"):
		c.tokenServer(w, r)
	case !knows:
		refuseToken(w, host)
	default:
		c.service(w, r)
	}
}
