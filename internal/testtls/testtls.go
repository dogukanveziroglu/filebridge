// Package testtls has certificates of every kind for tests, and a server with TLS that shows them. It passes on what comes to a server without
// TLS and writes it down, so it is also somebody who has put himself between a client and a server.
package testtls

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/certificate"
)

// Authority signs certificates.
type Authority struct {
	key         *ecdsa.PrivateKey
	certificate *x509.Certificate
}

// NewAuthority makes one. Nobody trusts it unless somebody gives its PEM to a computer.
func NewAuthority(name string) *Authority {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	return &Authority{key, c}
}

// PEM returns its certificate for those who trust it.
func (a *Authority) PEM() []byte { return inPEM("CERTIFICATE", a.certificate.Raw) }

func inPEM(kind string, content []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: content})
}

// Certificate makes one for this computer, which is 127.0.0.1 and 127.0.0.2. change can put a fault into it. Without an authority, it has signed
// itself.
func Certificate(t testing.TB, by *Authority, change func(*x509.Certificate)) *tls.Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048) // the only kind that can still be signed with SHA-1
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<60))
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "the NAS of somebody"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv4(127, 0, 0, 2)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if change != nil {
		change(template)
	}
	parent, signer := template, crypto.Signer(key)
	if by != nil {
		parent, signer = by.certificate, by.key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

// Files returns a certificate and its key as servers read them.
func Files(t testing.TB, c *tls.Certificate) (certificate, key []byte) {
	t.Helper()
	private, err := x509.MarshalPKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return inPEM("CERTIFICATE", c.Certificate[0]), inPEM("PRIVATE KEY", private)
}

// Fingerprint is that of a certificate, as a question about it has it.
func Fingerprint(c *tls.Certificate) string { return certificate.Fingerprint(c.Certificate[0]) }

// Front is the server.
type Front struct {
	listener net.Listener
	to       string

	mu     sync.Mutex
	shown  *tls.Certificate
	config *tls.Config // with that
	conns  []net.Conn
	got    bytes.Buffer // from all clients, in plain
	whenAt int          // how much more may come before the next line
	then   func()
}

// NewFront starts one that ends with the test.
func NewFront(t testing.TB, shown *tls.Certificate, to string) *Front {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &Front{listener: listener, to: to, shown: shown}
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns = append(f.conns, c)
			shown := f.shown
			if f.config == nil || f.config.Certificates[0].Leaf != shown.Leaf {
				f.config = &tls.Config{Certificates: []tls.Certificate{*shown}} // one for each, so that a session can go on
			}
			config := f.config
			f.mu.Unlock()
			go f.serve(tls.Server(c, config), shown)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		f.Cut()
	})
	return f
}

func (f *Front) serve(c *tls.Conn, shown *tls.Certificate) {
	defer func() { _ = c.Close() }()
	if c.Handshake() != nil {
		return
	}
	server, err := net.Dial("tcp", f.to)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = io.Copy(c, server)
		_ = c.Close()
	}()
	_, _ = io.Copy(io.MultiWriter(notes{f, shown}, server), c)
}

// notes writes down what comes over a connection with the certificate of now. What was on its way when it changed is no news.
type notes struct {
	*Front
	shown *tls.Certificate
}

func (n notes) Write(p []byte) (int, error) {
	n.mu.Lock()
	if n.shown == n.Front.shown {
		n.got.Write(p)
	}
	var then func()
	if n.whenAt -= len(p); n.then != nil && n.whenAt <= 0 {
		then, n.then = n.then, nil
	}
	n.mu.Unlock()
	if then != nil {
		then()
	}
	return len(p), nil
}

// Address is host:port.
func (f *Front) Address() string { return f.listener.Addr().String() }

// Show changes the certificate for the next connection, and ends the ones that there are.
func (f *Front) Show(c *tls.Certificate) {
	f.mu.Lock()
	f.shown = c
	f.mu.Unlock()
	f.Cut()
}

// Shown is the certificate of now.
func (f *Front) Shown() *tls.Certificate {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shown
}

// After calls do once, as soon as so many more bytes have come from clients.
func (f *Front) After(bytes int, do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.whenAt, f.then = bytes, do
}

// Cut ends all connections.
func (f *Front) Cut() {
	f.mu.Lock()
	conns := slices.Clone(f.conns)
	f.conns = nil
	f.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// Received returns what has come since the last time.
func (f *Front) Received() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	text := f.got.String()
	f.got.Reset()
	return text
}
