// Package certificate says whether this computer trusts the certificate of a server, and why not, in words for somebody who has never heard
// of one. See docs/design/engine.md, section 6.
package certificate

import (
	"cmp"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// Check does what a TLS library does by itself: somebody whom this computer trusts has signed the certificate, for this host and for now.
// chain is what the server has sent, its own certificate first.
func Check(chain []*x509.Certificate, host string) error { return check(chain, host, time.Time{}) }

func check(chain []*x509.Certificate, host string, at time.Time) error {
	if len(chain) == 0 {
		return errors.New("the server has shown no certificate")
	}
	between := x509.NewCertPool()
	for _, c := range chain[1:] {
		between.AddCert(c)
	}
	_, err := chain[0].Verify(x509.VerifyOptions{DNSName: host, Intermediates: between, CurrentTime: at})
	return err
}

// Fingerprint is the SHA-256 of a certificate, in the form in which browsers, openssl and the pages of a NAS show it.
func Fingerprint(content []byte) string {
	sum := sha256.Sum256(content)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}

// maxNames is how many names of a certificate a client gets. A server can put thousands into one.
const maxNames = 20

// Describe returns what people can compare. address is where the server is.
func Describe(c *x509.Certificate, address string) wire.Certificate {
	names := namesOf(c)
	return wire.Certificate{
		Address: address, Fingerprint: Fingerprint(c.Raw), Names: names[:min(len(names), maxNames)], SignedBy: signerOf(c),
		SelfSigned: isSelfSigned(c), ValidFrom: c.NotBefore.UTC(), ValidUntil: c.NotAfter.UTC(),
	}
}

// DescribeStored is Describe for one that the user has accepted before.
func DescribeStored(content []byte, address string, acceptedAt time.Time) wire.Certificate {
	d := wire.Certificate{Address: address, Fingerprint: Fingerprint(content), Names: []string{}}
	if c, err := x509.ParseCertificate(content); err == nil {
		d = Describe(c, address)
	}
	d.AcceptedAt = &acceptedAt
	return d
}

func namesOf(c *x509.Certificate) []string {
	names := []string{}
	add := func(name string) {
		if name = short(name); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, name := range c.DNSNames {
		add(name)
	}
	for _, ip := range c.IPAddresses {
		add(ip.String())
	}
	return names
}

// signerOf names who has signed a certificate by its own words, or whose it is if that is the same. Whoever makes one can write any name there, also
// that of an authority that this computer trusts, so our sentences never say more than that it says so.
func signerOf(c *x509.Certificate) string {
	return short(cmp.Or(c.Issuer.CommonName, strings.Join(c.Issuer.Organization, ", "), c.Issuer.String()))
}

// short cuts a name that no person can have written. The server decides what is in it, also whole sentences. So our own sentences have it in
// quotation marks, and it has none of these itself, or it could look as if filebridge said the rest.
func short(name string) string { return cut(name, 100) }

func cut(text string, longest int) string {
	text = strings.NewReplacer("“", `"`, "”", `"`).Replace(strings.ToValidUTF8(text, "?"))
	if letters := []rune(text); len(letters) > longest {
		return string(letters[:longest-1]) + "…"
	}
	return text
}

// isSelfSigned looks at the names and at the signature. Go does not check every old way to sign any more, and then the names have to do.
func isSelfSigned(c *x509.Certificate) bool {
	if string(c.RawIssuer) != string(c.RawSubject) || len(c.AuthorityKeyId) > 0 && string(c.AuthorityKeyId) != string(c.SubjectKeyId) {
		return false
	}
	err := c.CheckSignature(c.SignatureAlgorithm, c.RawTBSCertificate, c.Signature)
	return err == nil || errors.As(err, new(x509.InsecureAlgorithmError)) || errors.Is(err, x509.ErrUnsupportedAlgorithm)
}

// weak are the ways to sign that others can forge today.
var weak = map[x509.SignatureAlgorithm]string{
	x509.MD2WithRSA: "MD2", x509.MD5WithRSA: "MD5", x509.SHA1WithRSA: "SHA-1", x509.DSAWithSHA1: "SHA-1", x509.ECDSAWithSHA1: "SHA-1",
}

// Why returns sentences that say why this computer does not trust a certificate, the most important one first. There are none if it does.
//
// Who is trusted is for the system to say, and Go asks it on Windows and on a Mac. But it names one reason at most, and calls nearly everything an
// unknown authority on Windows. So what is wrong is read from the certificate itself, and the answer of the system only says whether there is more.
func Why(chain []*x509.Certificate, host string) []string {
	if len(chain) == 0 {
		return []string{"The server has shown no certificate."}
	}
	refused := Check(chain, host)
	if refused == nil {
		return nil
	}
	return reasons(chain[0], host, refused, func(at time.Time) error { return check(chain, "", at) }, runtime.GOOS == "darwin")
}

// A Mac wants more of a certificate that was made since then, see https://support.apple.com/en-us/103769: it says that it is for servers, and
// it is not valid for longer than this.
var strictOnAMac = time.Date(2019, 7, 1, 0, 0, 0, 0, time.UTC)

const longestOnAMac = 825 * 24 * time.Hour

// reasons is Why after the system has refused a certificate. ask asks it once more, about another day and for no name.
func reasons(c *x509.Certificate, host string, refused error, ask func(at time.Time) error, isMac bool) (why []string) {
	at := time.Now() // or everything else about an old certificate would be a question of its date too
	switch {
	case at.After(c.NotAfter):
		at = c.NotAfter
		why = append(why, fmt.Sprintf("It has run out: it was valid until %s.", day(c.NotAfter)))
	case at.Before(c.NotBefore):
		at = c.NotBefore
		why = append(why, fmt.Sprintf("It is not valid yet, but only from %s on. If that day is over, the clock of this computer is wrong.", day(c.NotBefore)))
	}
	if c.VerifyHostname(host) != nil {
		if names := namesOf(c); len(names) == 0 {
			why = append(why, fmt.Sprintf("It does not say for which address it is, so it can be the one of another server than %s.", host))
		} else {
			why = append(why, fmt.Sprintf("It is for another address: for %s, and not for %s.", list(names), host))
		}
	}
	if len(why) > 0 {
		if refused = ask(at); refused == nil {
			return why // nothing else is wrong
		}
	}
	found := len(why)
	if isSelfSigned(c) {
		why = append(why, "The server has signed it itself, so nobody else says that it is right.")
	}
	if how, isWeak := weak[c.SignatureAlgorithm]; isWeak {
		why = append(why, fmt.Sprintf("It is signed in an old way (%s), which others can forge today.", how))
	}
	if key, isRSA := c.PublicKey.(*rsa.PublicKey); isRSA && key.N.BitLen() < 2048 {
		why = append(why, fmt.Sprintf("Its key is short (%d bits), so others may be able to find it out.", key.N.BitLen()))
	}
	saysNoUse := len(c.ExtKeyUsage)+len(c.UnknownExtKeyUsage) == 0
	if !saysNoUse && !slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageServerAuth) && !slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageAny) {
		why = append(why, "It is made for something else than a server.")
	}
	isStrict := isMac && c.NotBefore.After(strictOnAMac)
	if isStrict && saysNoUse {
		why = append(why, "It does not say that it is for a server, and a Mac wants that.")
	}
	if isStrict && c.NotAfter.Sub(c.NotBefore) > longestOnAMac {
		why = append(why, "It is valid for more than 825 days, and a Mac takes no such certificate from a server.")
	}
	if len(why) > found {
		return why
	}
	invalid, isInvalid := errors.AsType[x509.CertificateInvalidError](refused)
	switch {
	case errors.As(refused, new(x509.UnknownAuthorityError)):
		return append(why, fmt.Sprintf("It says that “%s” has signed it. Anybody can write that, and nothing that the server has shown leads to somebody whom this computer trusts.", signerOf(c)))
	case isInvalid && invalid.Reason == x509.Expired && len(why) == 0: // and not this one, see above
		return []string{"It is valid, but one of the certificates behind it, of those who have signed it, has run out."}
	case isInvalid && invalid.Reason == x509.Expired:
		return append(why, "One of the certificates behind it, of those who have signed it, has run out.")
	}
	// A Mac says that nobody whom it trusts has signed it in the same way as anything else, and in words of its own.
	return append(why, fmt.Sprintf("It says that “%s” has signed it, and this computer says only this about it: “%s”.", signerOf(c), cut(strings.TrimPrefix(refused.Error(), "x509: "), 300)))
}

func day(t time.Time) string { return t.UTC().Format("2 January 2006") }

// list joins names in quotation marks, see short, and leaves some out if there are many.
func list(names []string) string {
	const shown = 4
	var parts []string
	for _, name := range names[:min(len(names), shown)] {
		parts = append(parts, "“"+name+"”")
	}
	if more := len(names) - shown; more > 0 {
		parts = append(parts, fmt.Sprintf("%d others", more))
	}
	if last := len(parts) - 1; last > 0 {
		return strings.Join(parts[:last], ", ") + " and " + parts[last]
	}
	return parts[0]
}

// Ask returns the question about a certificate that a server has shown. before is the one that the user has accepted for the same connection
// and address, or nil. All clients ask with these words.
func Ask(chain []*x509.Certificate, address, host string, before *wire.Certificate) wire.Certificate {
	c := Describe(chain[0], address)
	c.Why = Why(chain, host)
	const nothing = "Nothing was sent to whoever shows it: no password and no file."
	compare := "To be sure, compare the SHA-256 with that of the certificate in the settings of the server itself, often under “Security”. Many " +
		"servers do not show it there, but let you download the certificate. This command says it then: openssl x509 -noout -fingerprint -sha256 -in FILE. " +
		"If it is another one, somebody can be between you and the server."
	q := wire.CertificateQuestion{
		Title: "Is this your server " + address + "?",
		Text: []string{
			"A server shows a certificate to say who it is, as people show a passport. This computer does not trust the one of this server. " + nothing,
		},
		Advice: []string{
			"If this is your own server or a NAS at home, that is usual. If somebody else runs it, ask that person first.",
			"If this connection has worked before without this question, do not say yes until you know what has changed. The network of a hotel, a café " +
				"or an office can answer in place of your server, and it would get your password.",
			compare,
			"If you say yes, filebridge takes exactly this certificate, only for this connection and only at this address. If the server shows " +
				"another one later that this computer does not trust, filebridge asks again.",
		},
		Yes: "Trust this certificate",
	}
	if before != nil {
		when := ""
		if before.AcceptedAt != nil {
			when = " on " + day(*before.AcceptedAt)
		}
		q = wire.CertificateQuestion{
			Title: "The server " + address + " shows another certificate than before",
			Text: []string{
				"You have accepted a certificate of this server" + when + ". Now it shows another one, and this computer does not trust that either. " + nothing,
				"Servers get a new certificate now and then, usually once a year, so this can be right. But it can also be somebody between you and " +
					"the server who wants to have your password and your files.",
			},
			Advice: []string{
				compare,
				"If you say yes, filebridge takes the new certificate and forgets the old one, only for this connection and only at this address.",
			},
			Yes: "Trust the new certificate",
		}
	}
	c.Question = &q
	return c
}
