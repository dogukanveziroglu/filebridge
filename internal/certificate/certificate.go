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

// KeyOf names the key in a certificate. A server that gets a new certificate can keep it.
func KeyOf(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// maxNames is how many names of a certificate a client gets. A server can put thousands into one.
const maxNames = 20

// Describe returns what people can compare. address is where the server is.
func Describe(c *x509.Certificate, address string) wire.Certificate {
	names := namesOf(c)
	return wire.Certificate{
		Address: address, Fingerprint: Fingerprint(c.Raw), Names: names[:min(len(names), maxNames)], MoreNames: max(0, len(names)-maxNames), SignedBy: signerOf(c),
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
	why, _ := explain(chain, host)
	return why
}

// explain is Why, and reports whether each of the reasons is one that servers at home often have.
func explain(chain []*x509.Certificate, host string) (why []string, isUsual bool) {
	if len(chain) == 0 {
		return []string{"The server has shown no certificate."}, false
	}
	refused := Check(chain, host)
	if refused == nil {
		return nil, true
	}
	return reasons(chain[0], host, refused, func(at time.Time) error { return check(chain, "", at) }, runtime.GOOS == "darwin")
}

// A Mac wants more of a certificate that was made since then, see https://support.apple.com/en-us/103769: it says that it is for servers, and
// it is not valid for longer than this.
var strictOnAMac = time.Date(2019, 7, 1, 0, 0, 0, 0, time.UTC)

const longestOnAMac = 825 * 24 * time.Hour

// reasons is explain after the system has refused a certificate. ask asks it once more, about another day and for no name.
func reasons(c *x509.Certificate, host string, refused error, ask func(at time.Time) error, isMac bool) (why []string, isUsual bool) {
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
			return why, true // nothing else is wrong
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
		return why, true
	}
	invalid, isInvalid := errors.AsType[x509.CertificateInvalidError](refused)
	switch {
	case errors.As(refused, new(x509.UnknownAuthorityError)):
		return append(why, fmt.Sprintf("It says that “%s” has signed it. Anybody can write that, and nothing that the server has shown leads to somebody whom this computer trusts.", signerOf(c))), true
	case isInvalid && invalid.Reason == x509.Expired && len(why) == 0: // and not this one, see above
		return []string{"It is valid, but one of the certificates behind it, of those who have signed it, has run out."}, true
	case isInvalid && invalid.Reason == x509.Expired:
		return append(why, "One of the certificates behind it, of those who have signed it, has run out."), true
	}
	// A Mac says that nobody whom it trusts has signed it in the same way as anything else, and in words of its own. On the other systems, this is
	// for example an authority that Go trusts nowhere because of what was done with its key.
	isUsual = isMac && !strings.Contains(refused.Error(), "revoked")
	return append(why, fmt.Sprintf("It says that “%s” has signed it, and this computer says only this about it: “%s”.", signerOf(c), cut(strings.TrimPrefix(refused.Error(), "x509: "), 300))), isUsual
}

// hasOnlyRunOut reports whether this computer would trust a certificate if it were still the last day on which that is valid.
func hasOnlyRunOut(chain []*x509.Certificate, host string) bool {
	return time.Now().After(chain[0].NotAfter) && check(chain, host, chain[0].NotAfter) == nil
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

// Word is what somebody has to type if a server was trusted before. It is the one for a key that has changed, too.
const Word = "replace"

// Before is what is known about a server from the time before its question.
type Before struct {
	// Accepted is the certificate that the user has accepted for the same connection and address, or nil.
	Accepted *wire.Certificate
	// Key is that of the last certificate there that this computer has trusted, see KeyOf, or "".
	Key string
}

// Ask returns the question about a certificate that a server has shown. All clients ask with these words.
func Ask(chain []*x509.Certificate, address, host string, before Before) wire.Certificate {
	c := Describe(chain[0], address)
	why, isUsual := explain(chain, host)
	c.Why = why
	var q wire.CertificateQuestion
	switch {
	case before.Accepted != nil:
		q = anotherThanAccepted(address, *before.Accepted)
	case before.Key == "":
		q = firstQuestion(address, isUsual)
	case before.Key == KeyOf(chain[0]) && hasOnlyRunOut(chain, host):
		q = hasRunOut(address, chain[0].NotAfter)
	default:
		q = notTrustedAnyMore(address)
	}
	c.Question = &q
	return c
}

const (
	nothing = "Nothing was sent to whoever shows it: no password and no file."
	compare = "To be sure, compare the SHA-256 with that of the certificate in the settings of the server itself, often under “Security”. Many " +
		"servers do not show it there, but let you download the certificate. This command says it then: openssl x509 -noout -fingerprint -sha256 -in FILE. " +
		"If it is another one, somebody can be between you and the server."
	onlyHere = "If you say yes, filebridge takes exactly this certificate, only for this connection and only at this address."
)

func firstQuestion(address string, isUsual bool) wire.CertificateQuestion {
	begin := "If this is your own server or a NAS at home, that is usual. If somebody else runs it, ask that person first."
	if !isUsual { // the system knows more than that nobody has signed it, for example that it was called back
		begin = "The reason is none of those that are usual if somebody has made a certificate for a server of their own. A certificate can also have been called back, " +
			"because somebody has stolen its key. So say no, and ask whoever runs the server first."
	}
	return wire.CertificateQuestion{
		Title: "Is this your server " + address + "?",
		Text: []string{
			"A server shows a certificate to say who it is, as people show a passport. This computer does not trust the one of this server. " + nothing,
		},
		Advice: []string{
			begin,
			"The network of a hotel, a café or an office can also answer in place of your server, and after a yes it would get your password. So if you " +
				"are in one, or if this connection has worked before without this question, say no until you know more.",
			compare,
			onlyHere + " If the server shows another one later that this computer does not trust, filebridge asks again.",
		},
		Yes: "Trust this certificate",
	}
}

func anotherThanAccepted(address string, accepted wire.Certificate) wire.CertificateQuestion {
	when := ""
	if accepted.AcceptedAt != nil {
		when = " on " + day(*accepted.AcceptedAt)
	}
	return wire.CertificateQuestion{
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
		Yes:  "Trust the new certificate",
		Word: Word,
	}
}

// notTrustedAnyMore is for a server that this computer has trusted without asking anybody. That is the moment in which people lose a password:
// whoever has got used to the question about a NAS at home says yes to somebody else.
func notTrustedAnyMore(address string) wire.CertificateQuestion {
	return wire.CertificateQuestion{
		Title: "This computer does not trust " + address + " any more",
		Text: []string{
			"Before, this server had a certificate that this computer trusts, so nobody had to ask you. What answers there now shows one that it does not trust. " + nothing,
			"That can be the server itself, if something is wrong with its new certificate, or if the old one has run out. It can be a program that reads everything " +
				"on the way, such as a virus scanner on this computer or the network of a company. And it can be somebody between you and the server who wants to " +
				"have your password and your files.",
		},
		Advice: []string{
			"Say no first, and try it in another network, for example with the internet of your phone. If there is no question there, something in this network " +
				"answers in place of the server that you know.",
			"If the question comes there too, ask whoever runs the server what has changed.",
			compare,
			onlyHere + " Whoever shows it can read your password and your files then.",
		},
		Yes:  "Trust this certificate",
		Word: Word,
	}
}

// hasRunOut is for a certificate that this computer has trusted until its last day, with the key of before. Who does not have that key cannot
// use it, so it is the server that the user knows. That is why a button is enough here.
func hasRunOut(address string, until time.Time) wire.CertificateQuestion {
	return wire.CertificateQuestion{
		Title: "The certificate of " + address + " has run out",
		Text: []string{
			"This computer trusted it until " + day(until) + ". Every certificate has a last day, and this server has no new one yet. " + nothing,
			"It has the same key as before, and nobody can use it without that key. So this is the server that you know, unless somebody has stolen the key.",
		},
		Advice: []string{
			"If it is your server, give it a new certificate. Then nobody has to ask you. If somebody else runs it, tell that person.",
			"If " + day(until) + " is not over yet, the clock of this computer is wrong. Set it, and say no here.",
			"Until it has a new one, you can say yes. What speaks against it: a certificate has a last day so that a stolen key does not work for ever, and your yes has none.",
			onlyHere + " As soon as the server has one again that this computer trusts, that one counts too.",
		},
		Yes: "Trust it although it has run out",
	}
}
