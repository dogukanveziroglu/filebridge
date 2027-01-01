package acceptance

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Windows and macOS check certificates by themselves, with errors of their own, and with rules that Go does not have. All other tests go around that:
// with SSL_CERT_FILE, Go does not ask them. Here the engine does ask, and whatever the system says, the question comes before anything is sent, and
// its reasons are true. The log has what the system says about each certificate, for whoever cannot run this on that system.
//
// It uses only what the engine of the tests has on every system.
func TestCertificatesThatTheSystemChecks(t *testing.T) {
	for _, name := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
		t.Setenv(name, "") // as if it were not there; and so this is not parallel
	}
	e := start(t)
	authority := testtls.NewAuthority("Home of somebody")
	hour := time.Hour
	years := func(c *x509.Certificate) { c.NotAfter = c.NotBefore.AddDate(30, 0, 0) }
	old := func(c *x509.Certificate) { c.NotBefore, c.NotAfter = time.Now().Add(-3*hour), time.Now().Add(-hour) }
	other := func(c *x509.Certificate) { c.IPAddresses, c.DNSNames = nil, []string{"nas.example"} }
	noUse := func(c *x509.Certificate) { c.ExtKeyUsage = nil }
	const (
		itself, signer = "signed it itself", "“Home of somebody” has signed it"
		runOut, name   = "It has run out: it was valid until", "It is for another address: for “nas.example”, and not for 127.0.0.1."
		long, use      = "valid for more than 825 days", "does not say that it is for a server"
	)
	for _, test := range []struct {
		title  string
		by     *testtls.Authority
		change []func(*x509.Certificate)
		why    []string
		onAMac []string // besides these
	}{
		{"signed by itself", nil, nil, []string{itself}, nil},
		{"signed by an authority that nobody knows", authority, nil, []string{signer}, nil},
		{"for another name", authority, []func(*x509.Certificate){other}, []string{name, signer}, nil},
		{"run out", authority, []func(*x509.Certificate){old}, []string{runOut, signer}, nil},
		{"for 30 years, as many NAS systems make it", nil, []func(*x509.Certificate){years}, []string{itself}, []string{long}},
		{"for 30 years and for no use, by an authority", authority, []func(*x509.Certificate){years, noUse}, nil, []string{long, use}},
		{"run out and for another name", nil, []func(*x509.Certificate){old, other}, []string{runOut, name, itself}, nil},
	} {
		t.Run(test.title, func(t *testing.T) {
			make := func() *tls.Certificate {
				return testtls.Certificate(t, test.by, func(c *x509.Certificate) {
					for _, change := range test.change {
						change(c)
					}
				})
			}
			want := test.why
			if runtime.GOOS == "darwin" {
				want = append(want[:len(want):len(want)], test.onAMac...)
			}
			if len(want) == 0 { // where the system has no rule of its own for it
				want = []string{signer}
			}
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("one"), 0o600); err != nil {
				t.Fatal(err)
			}
			files := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(root), LockSystem: webdav.NewMemLS()})
			t.Cleanup(files.Close)
			first := make()
			server := testtls.NewFront(t, first, strings.TrimPrefix(files.URL, "http://"))
			var c wire.Connection
			options := map[string]string{"url": "https://" + server.Address(), "vendor": "other", "user": "me", "pass": "certificate-pass-2"}
			if err := e.do(http.MethodPost, "/v1/connections", wire.NewConnection{Label: test.title, Type: "webdav", Options: options}, &c); err != nil {
				t.Fatal(err)
			}

			asked := func(shown *tls.Certificate) *wire.Challenge {
				t.Helper()
				begin := time.Now()
				_, err := e.list(c.ID, "")
				took := time.Since(begin)
				about, ok := errors.AsType[*wire.Error](err)
				if !ok || about.Code != wire.CodeTrustRequired || about.Details == nil || about.Details.Challenge == nil || about.Details.Challenge.Certificate == nil {
					systemSays(t, shown)
					t.Fatalf("no question after %s: %v", took, err)
				}
				q := about.Details.Challenge
				t.Logf("asked after %s: %s\nwhy: %q", took.Round(time.Millisecond), q.Certificate.Question.Title, q.Certificate.Why)
				if q.Fingerprint != testtls.Fingerprint(shown) {
					t.Errorf("the question is about another certificate: %+v", q)
				}
				if got := server.Received(); got != "" {
					t.Errorf("before the yes, the server has got %q", got)
				}
				isTrue := len(q.Certificate.Why) == len(want)
				for _, text := range want {
					isTrue = isTrue && strings.Contains(strings.Join(q.Certificate.Why, "\n"), text)
				}
				if !isTrue {
					t.Errorf("the reasons are %q, and not those with %q", q.Certificate.Why, want)
				}
				if !isTrue || took > 10*time.Second {
					systemSays(t, shown)
				}
				return q
			}
			yes := func(q *wire.Challenge, decision string) {
				t.Helper()
				if err := e.do(http.MethodPost, "/v1/trust/"+q.ID, wire.TrustDecision{Decision: decision}, nil); err != nil {
					t.Fatal(err)
				}
				l, err := e.list(c.ID, "")
				if err != nil || len(l.Entries) != 1 || l.Entries[0].Name != "a.txt" {
					systemSays(t, first)
					t.Fatalf("after the yes: %+v, %v", l, err)
				}
			}
			q := asked(first)
			if testing.Verbose() {
				systemSays(t, first)
			}
			yes(q, wire.DecisionAccept)
			folder := t.TempDir()
			said, err := e.command("cp", c.ID+":a.txt", folder).CombinedOutput()
			if content, _ := os.ReadFile(filepath.Join(folder, "a.txt")); err != nil || string(content) != "one" {
				t.Errorf("the file has %q: %v, %s", content, err, said)
			}
			if server.Received() == "" {
				t.Error("this test does not see what the server gets")
			}

			second := make()
			server.Show(second)
			server.Received()
			if q = asked(second); q.OldFingerprint != testtls.Fingerprint(first) {
				t.Errorf("the other certificate is asked about as a new one: %+v", q)
			}
			yes(q, wire.DecisionReplace)
		})
	}
	if strings.Contains(readFile(t, e.log), "certificate-pass-2") {
		t.Error("the password is in the log")
	}
}

// systemSays writes down how this system answers about a certificate: for its address and now, as for a connection, without a name, and on its last
// day. The type and the text of an error are what the engine gets too.
func systemSays(t *testing.T, shown *tls.Certificate) {
	t.Helper()
	leaf, err := x509.ParseCertificate(shown.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s, the certificate: for %v %v, by %q, from %s to %s, for uses %v, signed with %s", runtime.GOOS, leaf.DNSNames, leaf.IPAddresses, leaf.Issuer, leaf.NotBefore, leaf.NotAfter, leaf.ExtKeyUsage, leaf.SignatureAlgorithm)
	for _, asked := range []struct {
		title string
		how   x509.VerifyOptions
	}{
		{"now, for its address", x509.VerifyOptions{DNSName: "127.0.0.1"}},
		{"now, for no name", x509.VerifyOptions{}},
		{"on its last day, for no name", x509.VerifyOptions{CurrentTime: leaf.NotAfter}},
	} {
		asked.how.Intermediates = x509.NewCertPool()
		begin := time.Now()
		_, err := leaf.Verify(asked.how)
		t.Logf("  %s: %T %v (after %s)", asked.title, err, err, time.Since(begin).Round(time.Millisecond))
		if invalid, ok := errors.AsType[x509.CertificateInvalidError](err); ok {
			t.Logf("    reason %d, detail %q, about this one: %t", invalid.Reason, invalid.Detail, invalid.Cert != nil && invalid.Cert.Equal(leaf))
		}
	}
}

// Some programs set SSL_CERT_FILE for themselves, and a terminal can hand it on to filebridge. On Linux that is one way to say who is trusted. On
// Windows and on a Mac people do that in the settings of the system, and an authority that they have added there must not be forgotten for it.
func TestOnlyTheSystemSaysWhoIsTrusted(t *testing.T) {
	t.Parallel()
	authority := testtls.NewAuthority("An authority of a variable")
	file := filepath.Join(t.TempDir(), "authorities")
	if err := os.WriteFile(file, authority.PEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	e := start(t, "SSL_CERT_FILE="+file)
	files := httptest.NewServer(&webdav.Handler{FileSystem: webdav.Dir(t.TempDir()), LockSystem: webdav.NewMemLS()})
	t.Cleanup(files.Close)
	server := testtls.NewFront(t, testtls.Certificate(t, authority, nil), strings.TrimPrefix(files.URL, "http://"))
	var c wire.Connection
	options := map[string]string{"url": "https://" + server.Address(), "vendor": "other", "user": "me", "pass": "certificate-pass-3"}
	if err := e.do(http.MethodPost, "/v1/connections", wire.NewConnection{Label: "NAS", Type: "webdav", Options: options}, &c); err != nil {
		t.Fatal(err)
	}
	_, err := e.list(c.ID, "")
	if runtime.GOOS == "linux" {
		if err != nil {
			t.Error(err)
		}
		return
	}
	if about, ok := errors.AsType[*wire.Error](err); !ok || about.Code != wire.CodeTrustRequired {
		t.Errorf("the variable decides: %v", err)
	}
}
