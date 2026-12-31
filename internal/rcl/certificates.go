package rcl

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/certificate"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/units"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	pkgsftp "github.com/pkg/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/fshttp"
	"golang.org/x/net/idna"
)

// This file asks about certificates that this computer does not trust, and transports.go brings the ones that the user has accepted to the
// connections for which they are. See docs/design/engine.md, section 6.

// tlsServer is a server that the options of a connection name, and that has to show a certificate.
type tlsServer struct {
	connection string // its id
	address    string // as in store.Certificate
	host       string // for which the certificate has to be
	// way is how FTP gets there, isExplicit says that it begins without TLS, and isOld that it does not take TLS 1.3.
	way               *sshServer
	isExplicit, isOld bool
	proxyOfThisSystem string // over which HTTP goes there, or ""
	hasBuckets        bool   // S3 can have the name of a bucket in front of the address
}

// TrustedServers remembers the servers whose certificate this computer has trusted, each as one connection leads there. If one shows another
// certificate later, the question about that is not the usual one of a server at home. What is lost only makes a question milder.
type TrustedServers interface {
	// KeyAt returns the key of the last certificate, see certificate.KeyOf, or "" if this computer has never trusted one there.
	KeyAt(connection, address string) string
	// Trusts notes the key of one, and reports whether it is the first there. It is called for each request, so it must not wait for a disk.
	Trusts(connection, address, key string) (isFirst bool)
}

// Remember says who does that. Call it before the first call that opens a connection.
func (r *Runtime) Remember(known TrustedServers) { r.certificates.known = known }

type nobodyRemembers struct{}

func (nobodyRemembers) KeyAt(string, string) string        { return "" }
func (nobodyRemembers) Trusts(string, string, string) bool { return false }

// tlsServers returns the servers for which the user can accept a certificate: those that the options of the connection name. A server to which
// one of them sends us on is not among them, and neither is one that signs people in.
//
// It has the providers of which an exception can be kept to their own connections, see transports.go, and that people have at home.
func tlsServers(provider, connection string, m configmap.Getter) []tlsServer {
	get := func(name string) string {
		value, _ := m.Get(name)
		return value
	}
	isOn := func(name string) bool {
		on, _ := strconv.ParseBool(get(name))
		return on
	}
	var addresses []string
	switch provider {
	case "ftp":
		if get("host") == "" || !isOn("tls") && !isOn("explicit_tls") {
			return nil
		}
		way := sshServer{sshOptions: sshOptions{Host: get("host"), Port: cmp.Or(get("port"), "21"), SocksProxy: get("socks_proxy"), HTTPProxy: get("http_proxy")}}
		way.address = strings.ToLower(way.Host) + ":" + way.Port
		if proxy := cmp.Or(way.SocksProxy, way.HTTPProxy); proxy != "" { // as in newSSHServer
			way.address += " via " + proxyAddress(proxy)
		}
		return []tlsServer{{connection: connection, address: way.address, host: way.Host, way: &way, isExplicit: isOn("explicit_tls"), isOld: isOn("disable_tls13")}}
	case "webdav":
		if get("unix_socket") == "" {
			addresses = []string{get("url")}
		}
	case "http":
		addresses = []string{get("url")}
	case "swift":
		addresses = []string{get("auth"), get("storage_url")}
	case "s3":
		endpoint := get("endpoint")
		if endpoint != "" && !strings.HasPrefix(endpoint, "http") { // as rclone does it
			endpoint = "https://" + endpoint
		}
		addresses = []string{endpoint}
	}
	var servers []tlsServer
	for _, address := range addresses {
		at, host := httpsAddress(address)
		if at == "" || slices.ContainsFunc(servers, func(s tlsServer) bool { return s.address == at }) {
			continue
		}
		s := tlsServer{connection: connection, address: at, host: host, hasBuckets: provider == "s3"}
		if u, err := url.Parse(address); err == nil {
			if proxy, err := http.ProxyFromEnvironment(&http.Request{URL: u}); err == nil && proxy != nil {
				s.proxyOfThisSystem = proxy.Host
			}
		}
		servers = append(servers, s)
	}
	return servers
}

// httpsAddress returns where an https address leads, as the HTTP library of Go dials it, but always in lower case, and the host in it. Both
// are "" for all other addresses.
func httpsAddress(address string) (at, host string) {
	u, err := url.Parse(address)
	if err != nil {
		return "", ""
	}
	return httpsPlace(u)
}

func httpsPlace(u *url.URL) (at, host string) {
	if u.Scheme != "https" || u.Hostname() == "" {
		return "", ""
	}
	host = u.Hostname()
	if ascii, err := idna.Lookup.ToASCII(host); err == nil { // before ToLower, which makes another name of İstanbul than the library
		host = ascii
	}
	host = strings.ToLower(host)
	return net.JoinHostPort(host, cmp.Or(u.Port(), "443")), host
}

// certificates keeps the questions about certificates that wait for the user.
type certificates struct {
	store  store.Store
	limits limits
	known  TrustedServers

	mu   sync.Mutex
	open map[place]*certificateQuestion
}

// place is a server as one connection sees it. Another connection to the same server has a question of its own.
type place struct{ connection, address string }

type certificateQuestion struct {
	challenge wire.Challenge
	content   []byte // the certificate that it is about
}

func newCertificates(s store.Store, l limits) *certificates {
	return &certificates{store: s, limits: l, known: nobodyRemembers{}, open: map[place]*certificateQuestion{}}
}

// trusts notes that this computer has trusted the certificate of a server. An open question about another one was the usual one, and it is not
// usual any more.
func (c *certificates) trusts(server tlsServer, shown *x509.Certificate) {
	if c.known.Trusts(server.connection, server.address, certificate.KeyOf(shown)) {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.open, place{server.connection, server.address})
	}
}

// acceptedAt returns the certificates that the user has accepted for the servers of one connection.
func (c *certificates) acceptedAt(servers []tlsServer) (a accepts) {
	if len(servers) == 0 {
		return a
	}
	saved, err := c.store.Connection(servers[0].connection)
	if err != nil {
		return a // rclone has made this one up, or whoever opens the connection hears why the store cannot be read
	}
	for _, server := range servers {
		if accepted, found := at(saved.Certificates, server.address); found {
			a.server, a.certificates = server, append(a.certificates, accepted)
		}
	}
	return a
}

func at(all []store.Certificate, address string) (store.Certificate, bool) {
	i := slices.IndexFunc(all, func(c store.Certificate) bool { return c.Address == address })
	if i < 0 {
		return store.Certificate{}, false
	}
	return all[i], true
}

// ask returns a question about the certificate that a server has just shown as an error, or nil if this computer trusts it or the user has
// accepted it for this connection.
func (c *certificates) ask(server tlsServer, chain []*x509.Certificate) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	where := place{server.connection, server.address}
	saved, err := c.store.Connection(server.connection)
	if err != nil {
		return err
	}
	old, hasOld := at(saved.Certificates, server.address)
	if hasOld && bytes.Equal(old.Content, chain[0].Raw) || certificate.Check(chain, server.host) == nil {
		delete(c.open, where)
		return nil
	}
	if q := c.open[where]; q != nil && bytes.Equal(q.content, chain[0].Raw) && time.Now().Before(q.challenge.ExpiresAt) {
		return certificateRequired(q.challenge)
	}
	maps.DeleteFunc(c.open, func(_ place, q *certificateQuestion) bool { return !time.Now().Before(q.challenge.ExpiresAt) })
	q := &certificateQuestion{content: chain[0].Raw, challenge: wire.Challenge{
		ID: strings.ToLower(rand.Text()), Address: server.address,
		ExpiresAt: time.Now().Add(c.limits.challenge).UTC().Truncate(time.Second),
	}}
	before := certificate.Before{Key: c.known.KeyAt(server.connection, server.address)}
	if hasOld {
		described := certificate.DescribeStored(old.Content, old.Address, old.AcceptedAt)
		before.Accepted, q.challenge.OldFingerprint = &described, described.Fingerprint
	}
	shown := certificate.Ask(chain, server.address, server.host, before)
	q.challenge.Certificate, q.challenge.Fingerprint = &shown, shown.Fingerprint
	c.open[where] = q
	return certificateRequired(q.challenge)
}

func certificateRequired(c wire.Challenge) error {
	format := "this computer does not trust the certificate of %s. %s"
	switch {
	case c.OldFingerprint != "":
		format = "%s shows another certificate than the one that you have accepted, and this computer does not trust it. %s"
	case c.NeedsReplace():
		format = "this computer does not trust %s any more. %s"
	}
	e := wire.Errorf(wire.CodeTrustRequired, format, c.Address, strings.Join(c.Certificate.Why, " "))
	e.Details = &wire.Details{Challenge: &c}
	return e
}

// answer saves the certificate of a question for its connection, and returns that. isOurs is false if there is no such question here.
func (c *certificates) answer(id string, replace bool) (connection string, isOurs bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for where, q := range c.open {
		if q.challenge.ID != id {
			continue
		}
		if !time.Now().Before(q.challenge.ExpiresAt) {
			delete(c.open, where)
			return "", true, errQuestionIsOver
		}
		if q.challenge.NeedsReplace() && !replace {
			return "", true, certificateRequired(q.challenge)
		}
		err := c.store.Edit(where.connection, nil, func(saved *store.Connection) error {
			// The user can have changed the address since, or have taken the old one back. Then this was not the question.
			old, hasOld := at(saved.Certificates, where.address)
			if hasOld && certificate.Fingerprint(old.Content) != q.challenge.OldFingerprint || !hasOld && q.challenge.OldFingerprint != "" {
				return errQuestionIsOver
			}
			servers := tlsServers(saved.Type, saved.ID, configmap.Simple(saved.Options))
			if !slices.ContainsFunc(servers, func(s tlsServer) bool { return s.address == where.address }) {
				return errQuestionIsOver
			}
			saved.Certificates = append(slices.DeleteFunc(saved.Certificates, func(other store.Certificate) bool { return other.Address == where.address }),
				store.Certificate{Address: where.address, Content: q.content, AcceptedAt: time.Now().UTC()})
			return nil
		})
		if err == nil || errors.Is(err, errQuestionIsOver) || wire.CodeOf(err) == wire.CodeNotFound {
			delete(c.open, where)
		}
		return where.connection, true, err
	}
	return "", false, nil
}

var errQuestionIsOver = wire.Errorf(wire.CodeNotFound, "this question about a certificate is unknown, answered or expired")

// withoutOld leaves out the accepted certificates of servers to which a connection does not lead any more.
func withoutOld(c *store.Connection) {
	if len(c.Certificates) == 0 {
		return
	}
	servers := tlsServers(c.Type, c.ID, configmap.Simple(c.Options))
	c.Certificates = slices.DeleteFunc(c.Certificates, func(old store.Certificate) bool {
		return !slices.ContainsFunc(servers, func(s tlsServer) bool { return s.address == old.Address })
	})
}

// TakeBack forgets the certificates that the user has accepted for a connection. The next use of it asks again.
func (r *Runtime) TakeBack(id string) error {
	err := r.store.Edit(id, nil, func(c *store.Connection) error {
		if len(c.Certificates) == 0 {
			return wire.Errorf(wire.CodeNotFound, "nobody has accepted a certificate for this connection")
		}
		c.Certificates = nil
		return nil
	})
	if err == nil {
		r.Invalidate(id)
	}
	return err
}

// isAboutCertificate reports whether a connection has failed because of the certificate of a server. Some backends keep only the text of
// an error. A server can also have it in an answer, about another server that it needs itself, and that is not about this connection.
func isAboutCertificate(err error) bool {
	if err == nil || wire.CodeOf(err) == wire.CodeTrustRequired {
		return false
	}
	return errors.As(err, new(*tls.CertificateVerificationError)) ||
		!isAnswer(err) && strings.Contains(err.Error(), "tls: failed to verify certificate: ")
}

// isAnswer reports whether a server has said what is in an error: over HTTP, FTP or SFTP.
func isAnswer(err error) bool {
	return httpStatus(err) != 0 || errors.As(err, new(*textproto.Error)) || errors.As(err, new(*pkgsftp.StatusError))
}

// isUnreadable reports whether a server has shown a certificate that the TLS library cannot even read. It has no type for that.
func isUnreadable(err error) bool {
	return err != nil && !isAnswer(err) && strings.Contains(err.Error(), "tls: failed to parse certificate from server: ")
}

// unreadableAt says what helps then. Nobody can be asked, because nobody can say what is in that certificate. What waits goes on by itself as soon
// as the server has another one.
func unreadableAt(name string, err error) error {
	return wire.Errorf(wire.CodeRemoteUnreachable, "%s shows a certificate that is made in a wrong way, so nobody can read it, and filebridge cannot ask you about it. "+
		"Nothing was sent there. Let the server make a new one: on a NAS, that is in its settings, often under “Security”: %w", name, err)
}

// aboutCertificate returns what to say if the certificate of a server was refused, or nil if that is not the problem. Nothing was sent to that
// server yet, because the TLS library ends the connection before.
//
// It looks at the certificate once more, at each server in the options of the connections that can be the one: some backends keep neither
// the certificate nor the address, and a question that nobody shows any more helps nobody. If all is well now, somebody has shown another one a
// moment ago. If none of them can be the one, it was a server for which there is no exception.
func (r *Runtime) aboutCertificate(ctx context.Context, err error, openings []*opening) error {
	failed, shown := failedServer(err)
	switch {
	case isUnreadable(err):
		name := failed.address
		if all := serversOf(openings); name == "" && len(all) > 0 && !hasTwoServers(openings) {
			name = all[0].address
		}
		return unreadableAt(cmp.Or(name, "the server"), err)
	case !isAboutCertificate(err):
		return nil
	}
	if on, ok := errors.AsType[*net.OpError](err); ok && on.Op == "proxyconnect" { // the one of the proxy itself, also for the services
		return wire.Errorf(wire.CodeRemoteUnreachable, "this computer does not trust the certificate of the proxy that HTTPS_PROXY names, over which the way to %s goes. Nothing was sent there, and filebridge makes no exception for a proxy; if the server is in your own network, add it to NO_PROXY: %w",
			cmp.Or(failed.address, "the server"), err)
	}
	proxy, proxyOfFTP, isSame, hasServers, isBucket, isUnseen := "", "", false, false, false, false
	// FTP does not say whose certificate was refused. With two servers in one step, it must not become a question about the other one.
	isKnown := failed.address != "" || !hasTwoServers(openings)
	for _, o := range openings {
		for _, server := range o.tlsServers() {
			hasServers = true
			switch {
			case failed.address != "" && failed.address != server.address:
				isBucket = isBucket || server.hasBuckets && strings.HasSuffix(failed.address, "."+server.address)
				continue
			case server.proxyOfThisSystem != "":
				proxy = server.proxyOfThisSystem
				continue
			}
			isSame = true
			progress(ctx)
			chain, lookErr := r.certificates.look(ctx, server)
			if lookErr != nil && server.isDirect() && isKnown {
				chain = shown // it takes no more connections, for example
			}
			if len(chain) == 0 {
				isUnseen = true
				if !server.isDirect() && isAboutCertificate(lookErr) {
					proxyOfFTP = proxyAddress(cmp.Or(server.way.SocksProxy, server.way.HTTPProxy))
				}
				continue
			}
			if asked := r.certificates.ask(server, chain); asked != nil {
				return notAbout(about(asked, server.connection), o.id)
			}
		}
	}
	name, why := cmp.Or(failed.address, "the server"), ""
	if len(shown) > 0 && failed.host != "" {
		why = strings.Join(certificate.Why(shown, failed.host), " ") + " "
	}
	text := func(format string, args ...any) error { // the same request can work later
		return wire.Errorf(wire.CodeRemoteUnreachable, format+": %w", append(args, err)...)
	}
	switch {
	case proxyOfFTP != "":
		return text("this computer does not trust the certificate of the proxy %s, which is in the options of this connection. Nothing was sent there, and filebridge makes no exception for a proxy", proxyOfFTP)
	case isUnseen:
		return text("%s has shown a certificate that this computer does not trust, and filebridge could not get there once more to ask you about it. Nothing was sent to whoever has shown it", name)
	case isSame:
		return text("a moment ago, %s has shown a certificate that this computer does not trust, and now it does not show it any more. Nothing was sent to whoever has shown it. If that goes on, somebody can be between you and the server", name)
	case proxy != "":
		return text("this computer does not trust the certificate of %s. %sfilebridge makes no exception there, because the way to it goes over the proxy %s; if the server is in your own network, add it to NO_PROXY", name, why, proxy)
	case isBucket:
		return text("this computer does not trust the certificate of %s. %sThe name of the bucket is in front of the address there, and filebridge only makes an exception for the address in the connection; switch on force_path_style, which leaves the bucket out of the name", name, why)
	case slices.ContainsFunc(openings, func(o *opening) bool { return failed.address != "" && failed.address == o.downloadsFrom() }):
		return text("this computer does not trust the certificate of %s, from which this connection downloads its files, see its setting download_url. %sNothing was sent there. filebridge asks only about the server in the setting endpoint; without download_url, the files come from that one", name, why)
	case hasServers && slices.ContainsFunc(openings, r.hasNoTLSServer):
		return text("this computer does not trust the certificate of %s. %sNothing was sent there. filebridge only makes an exception for a server whose address is in a connection over FTP, WebDAV, HTTP, S3 or Swift. What helps is a certificate from an authority that computers know, or, if one of the connections leads to that server under another address, to enter this one there", name, why)
	case hasServers:
		return text("the server of this connection has sent filebridge on to another one, %s, and this computer does not trust the certificate there. %sNothing was sent, and there is no exception for a server that is not in the connection; if it is the right one, enter its address in the connection", name, why)
	}
	return text("this computer does not trust the certificate of %s. %sfilebridge makes no exception for this kind of connection. What helps is a certificate from an authority that computers know, such as Let's Encrypt, or to add the one who has signed it to those that this computer trusts", name, why)
}

// hasNoTLSServer reports whether an opening leads to a server for which there is no exception. If one of several has failed there, it was perhaps
// this one, and nobody has sent us on.
func (r *Runtime) hasNoTLSServer(o *opening) bool {
	return len(o.tlsServers()) == 0 && !r.IsLocal(o.id)
}

// hasTwoServers reports whether more than one server with a certificate is behind some connections.
func hasTwoServers(openings []*opening) bool {
	all := serversOf(openings)
	return slices.ContainsFunc(all, func(s tlsServer) bool { return s.address != all[0].address })
}

func serversOf(openings []*opening) (all []tlsServer) {
	for _, o := range openings {
		all = append(all, o.tlsServers()...)
	}
	return all
}

// isDirect reports whether nobody else can have shown a certificate on the way there, such as a proxy that is reached with TLS.
func (s tlsServer) isDirect() bool {
	return s.way == nil || s.way.SocksProxy == "" && s.way.HTTPProxy == ""
}

// failedServer returns the server whose certificate was refused, and what it has shown, as far as an error has that.
func failedServer(err error) (server tlsServer, shown []*x509.Certificate) {
	if request := (*url.Error)(nil); errors.As(err, &request) {
		server.address, server.host = httpsAddress(request.URL)
	}
	if refused := (*tls.CertificateVerificationError)(nil); errors.As(err, &refused) {
		shown = refused.UnverifiedCertificates
	}
	return server, shown
}

// look connects to a server, reads its certificate and leaves. It sends nothing but the beginning of TLS, and over FTP the command for that.
func (c *certificates) look(ctx context.Context, server tlsServer) (chain []*x509.Certificate, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.limits.probe)
	defer cancel()
	conn, err := server.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	defer endWith(ctx, conn)()
	if server.isExplicit {
		if err := beginTLS(conn); err != nil {
			return nil, err
		}
	}
	config := &tls.Config{ServerName: server.host}
	if server.isOld {
		config.MaxVersion = tls.VersionTLS12 // as in backend/ftp/ftp.go:450
	}
	replaceCheck(config, func(state tls.ConnectionState) error {
		chain = state.PeerCertificates
		return errSeen // before anything is sent
	})
	if err = tls.Client(conn, config).HandshakeContext(ctx); len(chain) == 0 {
		return nil, fmt.Errorf("cannot read the certificate of %s: %w", server.address, err)
	}
	return chain, nil
}

func (s tlsServer) dial(ctx context.Context) (net.Conn, error) {
	if s.way != nil {
		return s.way.dial(ctx)
	}
	ctx, ci := fs.AddConfig(ctx)
	ci.Timeout = 0 // as in sshServer.dial
	return fshttp.NewDialer(ctx).DialContext(ctx, "tcp", s.address)
}

// beginTLS says to an FTP server that TLS begins. Until then anybody on the way can answer, and the reader has no limit of its own.
func beginTLS(conn net.Conn) (err error) {
	const isReady, begins, most = 220, 234, 1 << 20
	said := &io.LimitedReader{R: conn, N: most}
	defer func() {
		if err != nil && said.N <= 0 {
			err = wire.Errorf(wire.CodeRemoteError, "the server has sent more than %s before TLS begins", units.Size(most))
		}
	}()
	answers := textproto.NewReader(bufio.NewReader(said))
	if _, _, err := answers.ReadResponse(isReady); err != nil {
		return err
	}
	if _, err := conn.Write([]byte("AUTH TLS\r\n")); err != nil {
		return err
	}
	_, _, err = answers.ReadResponse(begins)
	return err
}
