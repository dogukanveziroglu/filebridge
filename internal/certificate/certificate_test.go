package certificate_test

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/certificate"
	"github.com/dogukanveziroglu/filebridge/internal/testtls"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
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
	many := parsed(t, testtls.Certificate(t, nil, func(c *x509.Certificate) {
		for i := range 25 {
			c.DNSNames = append(c.DNSNames, fmt.Sprintf("host%d", i))
		}
	}).Certificate[0])
	if d := certificate.Describe(many, "nas.example:443"); len(d.Names) != 20 || d.MoreNames != 7 { // two are the addresses of every certificate here
		t.Errorf("%d names, and %d more", len(d.Names), d.MoreNames)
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

// Whoever makes a certificate also writes who has signed it. That can be the name of somebody whom this computer trusts, or its own although somebody
// else has signed it, so the sentences only say what stands there.
func TestSignerIsOnlyAName(t *testing.T) {
	known := testtls.NewAuthority("An authority that everybody knows")
	file := filepath.Join(t.TempDir(), "authority")
	if err := os.WriteFile(file, known.PEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", file)
	for name, test := range map[string]struct {
		by   *testtls.Authority
		want string
		self bool
	}{
		"the name of a known authority": {testtls.NewAuthority("An authority that everybody knows"), "It says that “An authority that everybody knows” has signed it. Anybody can write that", false},
		"its own name":                  {testtls.NewAuthority("the NAS of somebody"), "It says that “the NAS of somebody” has signed it. Anybody can write that", false},
		"itself":                        {nil, "The server has signed it itself", true},
	} {
		leaf := parsed(t, testtls.Certificate(t, test.by, nil).Certificate[0])
		if why := certificate.Why([]*x509.Certificate{leaf}, "127.0.0.1"); len(why) != 1 || runtime.GOOS == "linux" && !strings.HasPrefix(why[0], test.want) {
			t.Errorf("%s: %q", name, why)
		}
		if d := certificate.Describe(leaf, "127.0.0.1:443"); d.SelfSigned != test.self {
			t.Errorf("%s: signed by itself: %t", name, d.SelfSigned)
		}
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
			why, isUsual := certificate.Reasons(leaf, "127.0.0.1", test.says, func(time.Time) error { return test.then }, test.isMac)
			if len(why) != len(test.want) || slices.ContainsFunc(test.want, func(text string) bool { return !strings.Contains(strings.Join(why, "\n"), text) }) {
				t.Errorf("%q", why)
			}
			if isUsual != (title != "nobody knows why") { // such as a certificate that was called back
				t.Errorf("usual for a server at home: %t", isUsual)
			}
		})
	}
}

// If the system refuses a certificate for a reason that has nothing to do with who has made it, nobody may hear that this is usual at home.
func TestUnusualReason(t *testing.T) {
	leaf := parsed(t, testtls.Certificate(t, nil, func(c *x509.Certificate) {
		c.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 2, 3, 4}, Critical: true, Value: []byte{5, 0}}}
		c.Subject.CommonName = "a name"
	}).Certificate[0])
	leaf.RawIssuer = []byte("somebody else")
	asked := certificate.Ask([]*x509.Certificate{leaf}, "127.0.0.1:443", "127.0.0.1", certificate.Before{})
	if advice := strings.Join(asked.Question.Advice, "\n"); runtime.GOOS == "linux" && (strings.Contains(advice, "that is usual") || !strings.Contains(advice, "So say no")) || len(asked.Why) != 1 {
		t.Errorf("%q\n%s", asked.Why, advice)
	}
}

// What is usual for a server at home stands only in the first question. If the server was trusted before, that would calm people in the wrong moment.
func TestOnlyTheFirstQuestionIsCalm(t *testing.T) {
	leaf := parsed(t, testtls.Certificate(t, nil, nil).Certificate[0])
	for name, test := range map[string]struct {
		before certificate.Before
		isCalm bool
		word   string
	}{
		"first":            {certificate.Before{}, true, ""},
		"trusted before":   {certificate.Before{Key: "another one"}, false, "replace"},
		"the same key":     {certificate.Before{Key: certificate.KeyOf(leaf)}, false, "replace"},
		"accepted before":  {certificate.Before{Accepted: &wire.Certificate{}}, false, "replace"},
		"both, one by one": {certificate.Before{Accepted: &wire.Certificate{}, Key: "another one"}, false, "replace"},
	} {
		c := certificate.Ask([]*x509.Certificate{leaf}, "nas.example:443", "nas.example", test.before)
		text := strings.Join(slices.Concat(c.Why, c.Question.Text, c.Question.Advice), "\n")
		if isCalm := strings.Contains(text, "at home"); isCalm != test.isCalm || c.Question.Word != test.word {
			t.Errorf("%s: the word is %q, and the text\n%s", name, c.Question.Word, text)
		}
		if test.word != "" && !strings.Contains(text, "somebody between you and") {
			t.Errorf("%s does not say what can have happened:\n%s", name, text)
		}
	}
}

// The engine does not always know that a connection has worked before, for example if that was with an older one. So the first question has to say
// when it is not usual, and how somebody can compare whose server does not show the SHA-256.
func TestFirstQuestionSaysWhenItIsNotUsual(t *testing.T) {
	leaf := parsed(t, testtls.Certificate(t, nil, nil).Certificate[0])
	asked := certificate.Ask([]*x509.Certificate{leaf}, "nas.example:443", "nas.example", certificate.Before{})
	advice := strings.Join(asked.Question.Advice, "\n")
	for _, text := range []string{"has worked before without this question", "The network of a hotel", "openssl x509 -noout -fingerprint -sha256"} {
		if !strings.Contains(advice, text) {
			t.Errorf("%q is missing in:\n%s", text, advice)
		}
	}
}
