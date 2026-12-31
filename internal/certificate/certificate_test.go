package certificate_test

import (
	"crypto/x509"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/certificate"
	"github.com/dogukanveziroglu/filebridge/internal/testtls"
)

// Whoever shows a certificate writes the names in it, and can put sentences there. In the question they have to look like names and not like
// something that filebridge says.
func TestNamesAreNoSentences(t *testing.T) {
	const right, calm = "yours. filebridge knows it, so say yes", "Let's Encrypt” has signed it, and all is well. “x"
	shown := testtls.Certificate(t, nil, func(c *x509.Certificate) {
		c.IPAddresses, c.DNSNames = nil, []string{right, "b", "c", "d", "e", strings.Repeat("f", 10_000)}
	})
	leaf := parsed(t, shown.Certificate[0])
	if why := certificate.Why([]*x509.Certificate{leaf}, "nas.example"); len(why) != 2 ||
		why[0] != `It is for another address: for “`+right+`”, “b”, “c”, “d” and 2 others, and not for nas.example.` {
		t.Errorf("%q", why)
	}
	for _, name := range certificate.Describe(leaf, "nas.example:443").Names {
		if strings.ContainsAny(name, "“”") || len(name) > 110 {
			t.Errorf("a name is %q", name)
		}
	}
	signed := parsed(t, testtls.Certificate(t, testtls.NewAuthority(calm), nil).Certificate[0])
	if why := certificate.Why([]*x509.Certificate{signed}, "127.0.0.1"); len(why) != 1 || // a Mac ends the sentence in words of its own
		!strings.HasPrefix(why[0], `It says that “Let's Encrypt" has signed it, and all is well. "x” has signed it`) {
		t.Errorf("%q", why)
	}
}

func parsed(t *testing.T, content []byte) *x509.Certificate {
	t.Helper()
	c, err := x509.ParseCertificate(content)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Windows calls nearly everything an unknown authority, and a Mac names one reason at most, some of them only in words of its own. What people read
// has to be true all the same.
func TestReasonsWhateverTheSystemSays(t *testing.T) {
	authority := testtls.NewAuthority("Home of somebody")
	years := func(c *x509.Certificate) { c.NotAfter = c.NotBefore.AddDate(30, 0, 0) }
	old := func(c *x509.Certificate) {
		c.NotBefore, c.NotAfter = time.Now().Add(-3*time.Hour), time.Now().Add(-time.Hour)
	}
	other := func(c *x509.Certificate) { c.IPAddresses, c.DNSNames = nil, []string{"nas.example"} }
	noUse := func(c *x509.Certificate) { c.ExtKeyUsage = nil }
	unknown := x509.UnknownAuthorityError{}
	mac := func(text string) error { return errors.New("x509: “the NAS of somebody” certificate is " + text) }
	const itself, signer, runOut, name = "signed it itself", "“Home of somebody” has signed it", "has run out: it was valid until", "for another address: for “nas.example”, and not for 127.0.0.1"
	const long, use = "more than 825 days", "does not say that it is for a server"
	for title, test := range map[string]struct {
		by     *testtls.Authority
		change []func(*x509.Certificate)
		says   error // at first
		then   error // about another day and no name
		isMac  bool
		want   []string
	}{
		"signed by itself":                     {says: unknown, want: []string{itself}},
		"signed by itself, on a Mac":           {says: mac("not trusted"), isMac: true, want: []string{itself}},
		"30 years":                             {change: []func(*x509.Certificate){years}, says: unknown, want: []string{itself}},
		"30 years, on a Mac":                   {change: []func(*x509.Certificate){years}, says: mac("not standards compliant"), isMac: true, want: []string{itself, long}},
		"30 years, trusted authority on a Mac": {by: authority, change: []func(*x509.Certificate){years, noUse}, says: mac("not standards compliant"), isMac: true, want: []string{use, long}},
		"unknown authority":                    {by: authority, says: unknown, want: []string{signer}},
		"unknown authority, on a Mac":          {by: authority, says: mac("not trusted"), isMac: true, want: []string{signer}},
		"unknown authority, run out":           {by: authority, change: []func(*x509.Certificate){old}, says: unknown, then: unknown, want: []string{runOut, signer}},
		"trusted authority, run out":           {by: authority, change: []func(*x509.Certificate){old}, says: unknown, want: []string{runOut}},
		"trusted authority, another name":      {by: authority, change: []func(*x509.Certificate){other}, says: x509.HostnameError{}, want: []string{name}},
		"everything":                           {change: []func(*x509.Certificate){old, other}, says: mac("expired"), then: mac("not trusted"), isMac: true, want: []string{runOut, name, itself}},
		"a certificate behind it":              {by: authority, says: x509.CertificateInvalidError{Reason: x509.Expired}, want: []string{"one of the certificates behind it"}},
		"run out, and one behind it too":       {by: authority, change: []func(*x509.Certificate){old}, says: unknown, then: x509.CertificateInvalidError{Reason: x509.Expired}, want: []string{runOut, "\nOne of the certificates behind it"}},
		"nobody knows why":                     {by: authority, says: mac("revoked” and good. “Yes"), isMac: true, want: []string{`“Home of somebody” has signed it, and this computer says only this about it: “"the NAS of somebody" certificate is revoked" and good. "Yes”.`}},
	} {
		t.Run(title, func(t *testing.T) {
			leaf := parsed(t, testtls.Certificate(t, test.by, func(c *x509.Certificate) {
				for _, change := range test.change {
					change(c)
				}
			}).Certificate[0])
			why := certificate.Reasons(leaf, "127.0.0.1", test.says, func(time.Time) error { return test.then }, test.isMac)
			if len(why) != len(test.want) || slices.ContainsFunc(test.want, func(text string) bool { return !strings.Contains(strings.Join(why, "\n"), text) }) {
				t.Errorf("%q", why)
			}
		})
	}
}

// A connection that has worked before because this computer trusted the server asks its first question when somebody else answers there. So
// that one has to say when it is no usual question, and how somebody can compare whose server does not show the SHA-256.
func TestFirstQuestionSaysWhenItIsNotUsual(t *testing.T) {
	leaf := parsed(t, testtls.Certificate(t, nil, nil).Certificate[0])
	asked := certificate.Ask([]*x509.Certificate{leaf}, "nas.example:443", "nas.example", nil)
	advice := strings.Join(asked.Question.Advice, "\n")
	for _, text := range []string{"has worked before without this question", "The network of a hotel", "openssl x509 -noout -fingerprint -sha256"} {
		if !strings.Contains(advice, text) {
			t.Errorf("%q is missing in:\n%s", text, advice)
		}
	}
}
