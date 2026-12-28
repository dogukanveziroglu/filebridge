package rcl

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/fshttp"
	"github.com/rclone/rclone/lib/proxy"
	"golang.org/x/crypto/ssh"
)

// sshServer is a server and the way to it, as the sftp backend sees them.
type sshServer struct {
	sshOptions
	address string   // as in store.TrustedKey
	before  *way.Way // the way to it over other servers, or nil
	leads   string   // the id of its connection if it leads to the one that somebody has asked for, or ""
}

// sshOptions are the options of the sftp backend that matter before the login. The
// policy refuses ciphers, key_exchange and macs; once it allows them, readKey must use
// them too.
type sshOptions struct {
	Host       string `config:"host"`
	Port       string `config:"port"`
	SocksProxy string `config:"socks_proxy"`
	HTTPProxy  string `config:"http_proxy"`
}

func newSSHServer(m configmap.Mapper) (sshServer, error) {
	var s sshServer
	if err := configstruct.Set(m, &s.sshOptions); err != nil {
		return s, wire.Errorf(wire.CodeOptionInvalid, "%w", err)
	}
	if s.Host == "" {
		return s, wire.Errorf(wire.CodeOptionInvalid, "the host is missing").WithField("host")
	}
	// rclone joins host and port as they are, which fails for a plain IPv6 address.
	if strings.Contains(s.Host, ":") && !strings.HasPrefix(s.Host, "[") {
		s.Host = "[" + s.Host + "]"
	}
	if s.Port == "" {
		s.Port = "22"
	}
	s.address = strings.ToLower(s.Host) + ":" + s.Port
	// Behind another proxy, the same private address is another server.
	if proxy := cmp.Or(s.SocksProxy, s.HTTPProxy); proxy != "" {
		s.address += " via " + proxyAddress(proxy)
	}
	return s, nil
}

// proxyAddress returns host:port of a proxy, which is given as an address or, for SOCKS,
// as user:password@host:port. The login must not get into the result.
func proxyAddress(proxy string) string {
	proxy, _ = policy.SplitURL(proxy)
	if u, err := url.Parse(proxy); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return strings.ToLower(proxy[strings.LastIndex(proxy, "@")+1:])
}

// dial connects to the server like the sftp backend does: over another one, through a proxy or directly.
func (s sshServer) dial(ctx context.Context) (net.Conn, error) {
	address := s.Host + ":" + s.Port
	if s.before != nil {
		return s.before.Dial(ctx, address)
	}
	ctx, ci := fs.AddConfig(ctx)
	ci.Timeout = 0 // else rclone moves our deadline with every byte
	dialer := &boundDialer{ctx: ctx, dialer: fshttp.NewDialer(ctx), release: func() {}}
	defer func() { dialer.release() }()
	switch {
	case s.SocksProxy != "":
		return proxy.SOCKS5Dial("tcp", address, s.SocksProxy, dialer)
	case s.HTTPProxy != "":
		proxyURL, err := url.Parse(s.HTTPProxy)
		if err != nil {
			return nil, err
		}
		return proxy.HTTPConnectDial("tcp", address, proxyURL, dialer)
	}
	return dialer.Dial("tcp", address)
}

// hostKeys decides which SSH servers are trusted. It asks a server for its key when
// necessary, and keeps the challenges that wait for the user's answer.
type hostKeys struct {
	running context.Context // ends all probes
	store   store.Store
	limits  limits

	mu      sync.Mutex
	servers map[string]*serverKey // by address
}

// serverKey is what we know about the key a server shows.
type serverKey struct {
	challenge *wire.Challenge // open until it expires
	asked     ssh.PublicKey   // the key of the challenge
	probe     *probe          // the last one
}

// probe is one connection to a server to read its key.
type probe struct {
	server  sshServer
	started time.Time
	done    chan struct{} // closed when the rest is set
	key     ssh.PublicKey
	err     error
	reached bool // there was a connection to the server itself
	counts  bool // the server has answered in some way
}

func newHostKeys(running context.Context, s store.Store, l limits) *hostKeys {
	return &hostKeys{running: running, store: s, limits: l, servers: make(map[string]*serverKey)}
}

// trusted returns the approved key of a server, or a trust_required error.
func (k *hostKeys) trusted(ctx context.Context, server sshServer) (store.TrustedKey, error) {
	key, found, err := k.store.TrustedKey(server.address)
	if err != nil {
		return key, err
	}
	if found {
		// While the user has not decided about a changed key, another attempt would only
		// be one more connection without a login.
		return key, k.openChallenge(server.address)
	}
	offered, err := k.offered(ctx, server, "")
	if err != nil {
		return key, err
	}
	if err := k.ask(server, offered); err != nil {
		return key, err
	}
	// The user has approved the key meanwhile, through another request.
	key, _, err = k.store.TrustedKey(server.address)
	return key, err
}

// changed asks a server that has failed a handshake for its key. It returns a
// trust_required error if the key is not the approved one, and nil if that is not the
// problem or cannot be found out.
func (k *hostKeys) changed(ctx context.Context, server sshServer) error {
	key, found, err := k.store.TrustedKey(server.address)
	if err != nil || !found {
		return nil
	}
	if err := k.openChallenge(server.address); err != nil {
		return err
	}
	offered, err := k.offered(ctx, server, key.Type)
	if err != nil {
		return nil
	}
	return k.ask(server, offered)
}

// openChallenge returns the open challenge of an address as an error, or nil.
func (k *hostKeys) openChallenge(address string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if s := k.servers[address]; s != nil && s.isOpen() {
		return trustRequired(*s.challenge)
	}
	return nil
}

func (s *serverKey) isOpen() bool {
	return s.challenge != nil && time.Now().Before(s.challenge.ExpiresAt)
}

// ask returns a challenge for the offered key as an error, or nil if the key is the
// approved one. Only one challenge per address is open at a time.
func (k *hostKeys) ask(server sshServer, offered ssh.PublicKey) error {
	address := server.address
	k.mu.Lock()
	defer k.mu.Unlock()
	s := k.servers[address]
	if s != nil && s.isOpen() {
		return trustRequired(*s.challenge)
	}
	// Look again under the lock: an answer that came after the caller looked must not
	// make a changed key pass for a new one.
	old, found, err := k.store.TrustedKey(address)
	if err != nil {
		return err
	}
	if found && old.Key == encodeKey(offered) {
		return nil
	}
	if s == nil {
		s = &serverKey{}
		k.servers[address] = s
	}
	s.asked = offered
	s.challenge = &wire.Challenge{
		ID:          strings.ToLower(rand.Text()),
		Address:     address,
		KeyType:     offered.Type(),
		Fingerprint: ssh.FingerprintSHA256(offered),
		ExpiresAt:   time.Now().Add(k.limits.challenge).UTC().Truncate(time.Second),
		Via:         server.via(),
	}
	if found {
		s.challenge.OldFingerprint = fingerprint(old)
	}
	return trustRequired(*s.challenge)
}

// answer stores the key of a challenge and returns the address. A challenge works once.
func (k *hostKeys) answer(id string, replace bool) (address string, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for address, s := range k.servers {
		if !s.isOpen() || s.challenge.ID != id {
			continue
		}
		// Look again under the lock: an import can have brought a key after the question. Then the
		// user does not know that this would replace one.
		old, found, err := k.store.TrustedKey(address)
		if err != nil {
			return "", err
		}
		if found && fingerprint(old) != s.challenge.OldFingerprint {
			delete(k.servers, address)
			break
		}
		if s.challenge.OldFingerprint != "" && !replace {
			return "", trustRequired(*s.challenge)
		}
		approved := store.TrustedKey{Address: address, Type: s.asked.Type(), Key: encodeKey(s.asked), ApprovedAt: time.Now().UTC()}
		if found {
			err = k.store.Trust(approved)
		} else {
			// The import can also come right now. This does not replace its key.
			err = k.store.AddAll(nil, []store.TrustedKey{approved})
		}
		if err != nil {
			return "", err
		}
		// The next problem with this server is a new one, which may need a new probe.
		delete(k.servers, address)
		if now, _, err := k.store.TrustedKey(address); err != nil || now.Key != approved.Key {
			break
		}
		return address, nil
	}
	return "", wire.Errorf(wire.CodeNotFound, "this question about a server key is unknown, answered or expired")
}

// settle ends the question about a server if the store has a key for it meanwhile. If the server has shown
// another one, the next question says that the key has changed.
func (k *hostKeys) settle(address string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if s := k.servers[address]; s == nil || !s.isOpen() {
		return
	}
	if _, found, err := k.store.TrustedKey(address); err == nil && found {
		delete(k.servers, address)
	}
}

// KeysAt asks the server of an SSH connection for its key at the address in options, which has not been saved yet. Nobody signs in there,
// so it gets no password. If the server shows the key that the user trusts at the address in c, it is the same one, because only that has
// the private half. Then this returns the key for the new address, and after it those of all servers behind the connection, whose
// addresses change with it. Otherwise, and without an answer in time, there are none.
func (r *Runtime) KeysAt(ctx context.Context, c store.Connection, options map[string]string) []store.TrustedKey {
	moved := c
	moved.Options = options
	key, found := r.trustedOnTheWay(c.ID, c)
	if !found {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, r.limits.probe)
	defer cancel()
	shown := make(chan ssh.PublicKey, 1) // after an error of Do, the function can still be running
	err := r.Do(ctx, func(ctx context.Context) error {
		o := &opening{} // it holds the way
		defer o.releaseWays()
		server, err := newSSHServer(configmap.Simple(options))
		if err == nil && options[jumpOption] != "" {
			err = r.lead(ctx, o, &server, options[jumpOption])
		}
		if err != nil {
			return err
		}
		offered, err := r.keys.offered(ctx, server, key.Type)
		shown <- offered
		return err
	})
	if err != nil || encodeKey(<-shown) != key.Key {
		return nil
	}
	if key.Address, err = r.addressOf(c.ID, moved); err != nil {
		return nil
	}
	keys := []store.TrustedKey{key}
	all, _ := r.store.Connections() // whoever is missing here is only asked once more
	for _, behind := range all {
		chain, err := r.chain(behind.ID)
		if err != nil || behind.ID == c.ID || !slices.ContainsFunc(chain, func(other store.Connection) bool { return other.ID == c.ID }) {
			continue
		}
		if key, found := r.trustedOnTheWay(behind.ID, c); found {
			if key.Address, err = r.addressOf(behind.ID, moved); err == nil {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// trustedOnTheWay returns the key that the user trusts at the server of an SSH connection. as has the options of one on the way there.
func (r *Runtime) trustedOnTheWay(id string, as store.Connection) (store.TrustedKey, bool) {
	address, err := r.addressOf(id, as)
	if err != nil {
		return store.TrustedKey{}, false
	}
	key, found, err := r.store.TrustedKey(address)
	return key, found && err == nil
}

// addressOf returns the address under which the store has the key of the server of a connection, as if one on the way there had other
// options.
func (r *Runtime) addressOf(id string, as store.Connection) (address string, err error) {
	chain, err := r.chain(id)
	if err != nil {
		return "", err
	}
	for _, c := range chain {
		if c.ID == as.ID {
			c = as
		}
		server, err := newSSHServer(configmap.Simple(c.Options))
		if err != nil {
			return "", err
		}
		if address != "" {
			server.address += " via " + address
		}
		address = server.address
	}
	return address, nil
}

func trustRequired(c wire.Challenge) error {
	format := "the key of the server %s has not been approved yet (%s)"
	if c.OldFingerprint != "" {
		format = "the key of the server %s has changed (now %s)"
	}
	e := wire.Errorf(wire.CodeTrustRequired, format, c.Address, c.Fingerprint)
	e.Details = &wire.Details{Challenge: &c}
	return e
}

func encodeKey(key ssh.PublicKey) string {
	return base64.StdEncoding.EncodeToString(key.Marshal())
}

// fingerprint never returns an empty string, which would mean that there is no key.
func fingerprint(key store.TrustedKey) string {
	raw, err := base64.StdEncoding.DecodeString(key.Key)
	if err != nil {
		return "unknown"
	}
	parsed, err := ssh.ParsePublicKey(raw)
	if err != nil {
		return "unknown"
	}
	return ssh.FingerprintSHA256(parsed)
}

// offered returns the key a server shows. Calls that arrive together share one probe,
// and its result is used again for a while: servers can block clients that connect and
// leave without logging in. The first caller gets no answer before the probe has ended,
// even if its context ends. Do does not wait for that.
func (k *hostKeys) offered(ctx context.Context, server sshServer, firstType string) (ssh.PublicKey, error) {
	for {
		k.mu.Lock()
		s := k.servers[server.address]
		if s == nil {
			s = &serverKey{}
			k.servers[server.address] = s
		}
		p := s.probe
		if p == nil || p.isOld(k.limits.reprobe) {
			p = &probe{server: server, started: time.Now(), done: make(chan struct{})}
			s.probe = p
			k.mu.Unlock()
			// Not with ctx: the others must not depend on how long this caller waits.
			key, reached, err := readKey(k.running, server, firstType, k.limits.probe)
			if err != nil {
				p.err = mapError(err)
			}
			// A server that was down or silent, or a proxy that was, may be asked again at once,
			// so that a short hiccup stays short.
			var network net.Error
			p.key, p.reached, p.counts = key, reached, reached && !(errors.As(err, &network) && network.Timeout())
			close(p.done)
			return p.key, p.err
		}
		k.mu.Unlock()
		select {
		case <-p.done:
			// Somebody else can have another account at the proxy or at the server on the way, and only that one has failed.
			if p.err == nil || p.reached || p.server.goesLike(server) || ctx.Err() != nil {
				return p.key, p.err
			}
		case <-ctx.Done():
			return nil, endError(ctx)
		}
	}
}

// goesLike reports whether two servers with the same address are also reached with the same accounts.
func (s sshServer) goesLike(other sshServer) bool {
	return s.before == other.before && s.SocksProxy == other.SocksProxy && s.HTTPProxy == other.HTTPProxy
}

// isOld reports whether a new probe is allowed.
func (p *probe) isOld(interval time.Duration) bool {
	select {
	case <-p.done:
		return !p.counts || time.Since(p.started) >= interval
	default:
		return false
	}
}

var errSeen = errors.New("key seen")

// readKey connects to a server like the sftp backend does, reads its key and leaves
// before the login. reached says whether there was a connection to the server itself, and
// not only to a proxy or to a server on the way there.
func readKey(ctx context.Context, server sshServer, firstType string, limit time.Duration) (key ssh.PublicKey, reached bool, err error) {
	if server.before != nil { // the servers on the way have limits of their own
		if err := server.before.Open(ctx); err != nil {
			return nil, false, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	conn, err := server.dial(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("cannot connect to %s: %w", server.address, err)
	}
	defer func() { _ = conn.Close() }()
	defer endWith(ctx, conn)()

	config := &ssh.ClientConfig{
		ClientVersion:     sshVersion(ctx),
		HostKeyAlgorithms: hostKeyAlgorithms(firstType),
		HostKeyCallback: func(_ string, _ net.Addr, seen ssh.PublicKey) error {
			key = seen
			return errSeen // before the login
		},
	}
	_, _, _, err = ssh.NewClientConn(conn, server.Host+":"+server.Port, config)
	if key == nil {
		if server.before != nil && ctx.Err() != nil {
			err = os.ErrDeadlineExceeded // a connection over another server only says that it is closed
		}
		return nil, true, fmt.Errorf("cannot read the key of the server %s: %w", server.address, err)
	}
	return key, true, nil
}

// hostKeyAlgorithms lists what we accept, best first, after the algorithms of the given
// key type. Certificates are missing because their keys cannot be pinned. ssh-rsa is
// weak and only there for old servers that have nothing else.
func hostKeyAlgorithms(firstType string) []string {
	algorithms := []string{
		ssh.KeyAlgoED25519,
		ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA,
	}
	first := func(algorithm string) bool {
		return algorithm == firstType || firstType == ssh.KeyAlgoRSA && strings.HasPrefix(algorithm, "rsa-sha2-")
	}
	slices.SortStableFunc(algorithms, func(a, b string) int {
		switch {
		case first(a) && !first(b):
			return -1
		case first(b) && !first(a):
			return 1
		default:
			return 0
		}
	})
	return algorithms
}

// sshVersion is what we say to be when we connect ourselves, as the sftp backend does.
func sshVersion(ctx context.Context) string { return "SSH-2.0-" + fs.GetConfig(ctx).UserAgent }

// boundDialer ends its connection with ctx, also during the talk with a proxy, until release is called.
type boundDialer struct {
	ctx     context.Context
	dialer  *fshttp.Dialer
	release func()
}

func (d *boundDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := d.dialer.DialContext(d.ctx, network, address)
	if err != nil {
		return nil, err
	}
	d.release = endWith(d.ctx, conn)
	return conn, nil
}

// endWith ends everything that waits for a connection when ctx ends, until release is called.
func endWith(ctx context.Context, conn net.Conn) (release func()) {
	stop := context.AfterFunc(ctx, func() {
		if conn.SetDeadline(time.Unix(1, 0)) != nil {
			_ = conn.Close() // one that leads over another server has no deadlines
		}
	})
	return func() { stop() }
}

// isHandshakeError reports whether an SSH connection failed before the login. rclone
// has no type for it, so the text must do.
func isHandshakeError(err error) bool {
	text := said(err, "ssh: handshake failed")
	return text != "" && !strings.Contains(text, "unable to authenticate") // the server was the right one if it came to a login
}
