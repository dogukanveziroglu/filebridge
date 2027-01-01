package rcl

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/overview"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/hash"
	"golang.org/x/crypto/ssh"
)

const (
	// jumpOption names the connection through which a server is reached. rclone does not know it.
	jumpOption = "jump"
	// onlyAWay is the provider of an SSH server that leads to others and has no files for us, such as a bastion.
	onlyAWay = "ssh"
)

// forAWay are the options of SFTP that say where a server is and how to sign in there.
var forAWay = []string{
	"host", "user", "port", "pass", "key_pem", "key_file", "key_file_pass", "pubkey", "pubkey_file", "key_use_agent",
	"known_hosts_file", "pin_host_key", "host_keys", "host_key_algorithms", "ask_password",
	"use_insecure_cipher", "ciphers", "key_exchange", "macs", "socks_proxy", "http_proxy",
}

// installJump adds the option and the provider to those of rclone. It has to come before the guard.
func installJump() {
	sftp, err := fs.Find("sftp")
	if err != nil {
		panic(err) // the program is built without it
	}
	jump := fs.Option{
		Name:    jumpOption,
		Default: "", // rclone cannot read the values of an option without one
		Help:    "Connection through which this server is reached, as with ProxyJump in SSH.\n\nfilebridge signs in there first and goes on from there. Leave empty to connect directly.",
	}
	options := slices.DeleteFunc(slices.Clone(sftp.Options), func(o fs.Option) bool { return !slices.Contains(forAWay, o.Name) })
	sftp.Options = append(sftp.Options, jump)
	fs.Register(&fs.RegInfo{
		Name:        onlyAWay,
		Description: "SSH server that only leads to others",
		NewFs:       newNoFiles,
		Overview:    new(overview.BackendConfig), // or rclone reports an error that it has none
		Options:     append(options, jump),
	})
}

// lead signs in to the servers that lead to another one, and puts them in front of it. jump is the connection right before it.
func (r *Runtime) lead(ctx context.Context, o *opening, server *sshServer, jump string) error {
	if server.SocksProxy != "" || server.HTTPProxy != "" {
		return wire.Errorf(wire.CodeOptionInvalid, "a server is reached through another connection or through a proxy, and not both").WithField(jumpOption)
	}
	before, last, err := r.signInOver(ctx, o, jump)
	if err != nil {
		return err
	}
	server.behind(before, last)
	return nil
}

// behind says that the way to a server ends with another one.
func (s *sshServer) behind(before *way.Way, last sshServer) {
	s.before = before
	s.address += " via " + last.address
}

// via returns the servers on the way to this one, from the outside in.
func (s sshServer) via() (hops []wire.Hop) {
	for w := s.before; w != nil; w = w.Before {
		hops = append(hops, wire.Hop{Connection: w.ID, Label: w.Label(), Address: w.Address})
	}
	slices.Reverse(hops)
	return hops
}

// signInOver signs in to a server that leads to others, and before that to those that lead to it, from the outside in: nobody can
// ask one for its key before the sign-in at the one before it. The opening holds the ways until its backends have closed.
func (r *Runtime) signInOver(ctx context.Context, o *opening, id string) (over *way.Way, last sshServer, err error) {
	chain, err := r.chain(id)
	if err != nil {
		return nil, last, err
	}
	// The end of the engine does not wait for a sign-in, which can wait for a person.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(r.running, cancel)()
	for _, c := range chain {
		if !o.refersTo(c.ID) { // the guard has seen the connection itself
			if _, ok := o.saw(c.ID, c.Type); !ok { // a change of this one would not reach the opening
				return nil, last, errNested
			}
		}
		server, options, err := r.serverOnTheWay(c)
		if err != nil {
			return nil, last, about(err, c.ID)
		}
		if over != nil {
			server.behind(over, last)
		}
		if over, err = r.ways.Get(r.wayOver(ctx, server, c, over, options)); err != nil {
			return nil, last, errStopping
		}
		o.addWay(over)
		o.addServer(server)
		open := over.Open
		// Somebody asks for this server, and not for one behind it. For files, only a person does: each backend comes through here too.
		if c.ID == o.id && (c.Type == onlyAWay || way.HasPerson(ctx)) {
			open = over.Check
		}
		if err := open(ctx); err != nil {
			return nil, last, mapError(err)
		}
		if way.HasPerson(ctx) { // what waits for this one can go on, whatever becomes of the next one
			r.signedIn(c.ID)
		}
		r.mu.Lock()
		isForgotten := o.forgotten
		r.mu.Unlock()
		if isForgotten {
			// A person at the SSH agent has taken some time, and other attempts have begun meanwhile. The next server would get the same
			// password from each of them.
			return nil, last, errNoProgress
		}
		last = server
	}
	return over, last, nil
}

// chain returns the connections that end with id, from the outside in.
func (r *Runtime) chain(id string) (chain []store.Connection, err error) {
	for id != "" {
		if slices.ContainsFunc(chain, func(c store.Connection) bool { return c.ID == id }) {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "the servers on the way lead to each other in a circle").WithField(jumpOption)
		}
		c, err := r.store.Connection(id)
		if wire.CodeOf(err) == wire.CodeNotFound {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "the connection that leads there does not exist any more").WithField(jumpOption)
		}
		if err != nil {
			return nil, err
		}
		if c.Type != "sftp" && c.Type != onlyAWay {
			return nil, wire.Errorf(wire.CodeOptionInvalid, "%q is no SSH server, so it leads nowhere", c.Label).WithField(jumpOption)
		}
		chain = append(chain, c)
		id = c.Options[jumpOption]
	}
	slices.Reverse(chain)
	return chain, nil
}

// serverOnTheWay returns the server of a connection and its options, for which the same rules hold as for a backend.
func (r *Runtime) serverOnTheWay(c store.Connection) (server sshServer, options map[string]string, err error) {
	provider, err := fs.Find(c.Type)
	if err != nil {
		return server, nil, err
	}
	access := r.config.newAccess(c.ID, nil, nil)
	m := fs.ConfigMap(provider.Prefix, provider.Options, c.ID, nil)
	if options, err = r.checkOptions(c.Type, provider.Options, m); err == nil {
		err = access.fits() // or the old server could get the new password
	}
	if err != nil {
		return server, nil, err
	}
	if server, err = newSSHServer(configmap.Simple(options)); err != nil {
		return server, nil, err
	}
	if options[jumpOption] != "" && (server.SocksProxy != "" || server.HTTPProxy != "") {
		return server, nil, wire.Errorf(wire.CodeOptionInvalid, "%q is reached through another connection or through a proxy, and not both", c.Label).WithField(jumpOption)
	}
	server.leads = c.ID
	options = maps.Clone(options)
	maps.DeleteFunc(options, func(name, value string) bool { return !slices.Contains(forAWay, name) || value == "" })
	return server, options, nil
}

// wayOver describes the way over a server. Its key is checked again each time that it connects.
func (r *Runtime) wayOver(ctx context.Context, server sshServer, c store.Connection, before *way.Way, options map[string]string) way.Server {
	return way.Server{
		ID:      c.ID,
		Asks:    r.asksPerson(c),
		Wants:   func(asks bool) { r.setAsks(c.ID, asks) },
		Alone:   func() { r.signedIn(c.ID) },
		Label:   r.nameOf(c),
		Address: server.Host + ":" + server.Port,
		Version: sshVersion(ctx),
		Options: options,
		Before:  before,
		Dial:    server.dial,
		Key: func(ctx context.Context) (ssh.PublicKey, []string, error) {
			key, err := r.keys.trusted(ctx, server)
			if err != nil {
				return nil, nil, r.unanswered(c, err)
			}
			raw, err := base64.StdEncoding.DecodeString(key.Key)
			if err != nil {
				return nil, nil, err
			}
			parsed, err := ssh.ParsePublicKey(raw)
			return parsed, hostKeyAlgorithms(key.Type), err
		},
		SignIn: func(try func(changed map[string]string) error) error {
			whole := configmap.Simple(maps.Clone(options))
			whole[jumpOption] = c.Options[jumpOption] // the same address behind another server is another one
			_, err := r.signInWith(usedCertificate(whole), nil, func(changed configmap.Simple) error { return try(changed) })
			return err
		},
		Changed: func(ctx context.Context, err error) error {
			if !isHandshakeError(err) {
				return nil
			}
			if changed := r.keys.changed(ctx, server); changed != nil {
				return about(changed, c.ID)
			}
			return nil
		},
	}
}

// nameOf returns what tells the name of a connection. A way can stay open for days, and somebody can change the name meanwhile.
func (r *Runtime) nameOf(c store.Connection) func() string {
	return func() string {
		if now, err := r.store.Connection(c.ID); err == nil {
			return now.Label
		}
		return c.Label // it is deleted
	}
}

// Named names a connection in an error about one of its options. Whoever reads that can have come there through another connection, which has no such
// option. As long as it has no name, as while somebody makes it, it is the only one that can be meant.
func (r *Runtime) Named(connection string) string {
	if label := r.lenses.Label(connection); label != connection {
		return "“" + label + "”"
	}
	return "this connection"
}

// unanswered names the server in the error of a question for its key.
func (r *Runtime) unanswered(c store.Connection, err error) error {
	switch wire.CodeOf(err) {
	case wire.CodeRemoteUnreachable, wire.CodeRemoteTimeout, wire.CodeRemoteError:
		if e := (*wire.Error)(nil); errors.As(err, &e) && (e.Details == nil || e.Details.Connection == "") {
			return &way.Error{Server: way.Server{ID: c.ID, Label: r.nameOf(c)}, Kind: way.Unreachable, About: c.ID, Err: reworded{err, e.Message}}
		}
	}
	return about(err, c.ID)
}

// about names the connection that an error is about, unless it names one already or id is empty.
func about(err error, id string) error {
	var known *wire.Error
	if !errors.As(err, &known) || id == "" {
		return err
	}
	named, details := *known, wire.Details{}
	if known.Details != nil {
		details = *known.Details
	}
	if details.Connection == "" {
		details.Connection = id
	}
	named.Details = &details
	return &named
}

// notAbout leaves the connection out of an error if it is the one that somebody has asked for.
func notAbout(err error, id string) error {
	var known *wire.Error
	if !errors.As(err, &known) || known.Details == nil || known.Details.Connection != id {
		return err
	}
	named, details := *known, *known.Details
	details.Connection = ""
	named.Details = &details
	if details.Field == "" && details.Challenge == nil && details.Asked == "" && details.SignIn == "" {
		named.Details = nil
	}
	return &named
}

// wayError says what has failed on a way, and at which server.
func wayError(failed *way.Error) error {
	name, quoted := strconv.Quote(failed.Server.Label()), "“"+failed.Server.Label()+"”"
	var e *wire.Error
	asked := ""
	switch failed.Kind {
	case way.Asks:
		asked = failed.Asked
		e = wire.Errorf(wire.CodeCodeRequired, "%w", reworded{failed.Err, quoted + " wants something at the sign-in that only you have, such as a one-time code; sign in to it"})
	case way.NoSignIn:
		code := errorCode(failed.Err)
		if known := keyError(failed.Err, name); known != nil {
			errors.As(known, &e)
			e = wire.Errorf(e.Code, "cannot sign in to the jump server %s: %w", name, reworded{known, e.Message})
		} else if failed.Answered && failed.Refused {
			// The server never says which of the two it was, and the code is the one that has changed since.
			e = wire.Errorf(code, "%s has not let you in; the code can be wrong, too old or used already, or the server has another password for you by now: %w", quoted, failed.Err)
			asked = failed.Asked // Clean removes secrets from it, and shortens it only then
		} else if code == wire.CodeRemoteAuthFailed {
			e = wire.Errorf(code, "the jump server %s refused the sign-in: %w", name, failed.Err)
		} else {
			e = wire.Errorf(code, "the sign-in at the jump server %s did not come to an end: %w", name, failed.Err)
		}
	case way.Forbidden:
		e = wire.Errorf(wire.CodeRemoteDenied, "the jump server %s does not allow connections to %s; its owner has to allow them (AllowTcpForwarding, PermitOpen): %w", name, failed.Target, failed.Err)
	case way.NoTarget:
		e = wire.Errorf(wire.CodeRemoteUnreachable, "the jump server %s cannot reach %s: %w", name, failed.Target, failed.Err)
	default:
		if isHandshakeError(failed.Err) && errorCode(failed.Err) == wire.CodeRemoteError {
			// It has answered, and it says the same each time, for example if the two have no algorithm in common.
			e = wire.Errorf(wire.CodeRemoteError, "filebridge and the jump server %s do not understand each other: %w", name, failed.Err)
			break
		}
		e = wire.Errorf(wire.CodeRemoteUnreachable, "the jump server %s cannot be reached: %w", name, failed.Err)
	}
	if failed.About != "" {
		e.Details = &wire.Details{Connection: failed.About, Asked: asked}
	}
	if failed.Kind == way.Asks {
		e.Details.SignIn = failed.About
	}
	return e
}

type startedKey struct{}

// failureOnTheWay returns why rclone could not connect to a server behind others. All that rclone knows is that the SOCKS server
// has said no. Only failures since the start of the work in ctx count, because others use the same way.
func failureOnTheWay(ctx context.Context, err error, openings []*opening) error {
	started, _ := ctx.Value(startedKey{}).(time.Time)
	if !strings.Contains(err.Error(), "socks connect") {
		return nil
	}
	for _, o := range openings {
		o.mu.Lock()
		insides := slices.Clone(o.insides)
		o.mu.Unlock()
		for _, i := range insides {
			if failed := i.failure(started); failed != nil {
				return notAbout(asTarget(failed, i.over.ID), o.id)
			}
		}
		for _, server := range o.sshServers() {
			if server.before == nil {
				continue
			}
			if failed := server.before.Failure(net.JoinHostPort(strings.Trim(server.Host, "[]"), server.Port), started); failed != nil {
				return failed
			}
		}
	}
	return nil
}

func (o *opening) addWay(w *way.Way) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ways = append(o.ways, w)
}

// waitsForAgent returns an error that says so if one of the openings waits for the SSH agent at the moment, or nil. The server has done
// nothing wrong then.
func (r *Runtime) waitsForAgent(openings ...*opening) error {
	for _, o := range openings {
		o.mu.Lock()
		ways := slices.Clone(o.ways)
		o.mu.Unlock()
		for _, w := range ways {
			if err := w.WaitsForAgent(); err != nil {
				return r.Clean(notAbout(mapError(err), o.id))
			}
		}
	}
	return nil
}

func (o *opening) releaseWays() {
	o.mu.Lock()
	ways := o.ways
	o.ways = nil
	o.mu.Unlock()
	for _, w := range ways {
		w.Release()
	}
}

// noFiles is the backend for a server that only leads to others. Opening it is the sign-in there, which the guard does, and all
// that can be checked.
type noFiles struct {
	name     string
	features *fs.Features
}

func newNoFiles(ctx context.Context, name, _ string, _ configmap.Mapper) (fs.Fs, error) {
	f := &noFiles{name: name}
	f.features = (&fs.Features{}).Fill(ctx, f)
	return f, nil
}

var errNoFiles = wire.Errorf(wire.CodeBadRequest, "this connection only leads to other servers, and has no files")

func (f *noFiles) Name() string             { return f.name }
func (f *noFiles) Root() string             { return "" }
func (f *noFiles) String() string           { return "SSH server " + f.name }
func (f *noFiles) Precision() time.Duration { return fs.ModTimeNotSupported }
func (f *noFiles) Hashes() hash.Set         { return hash.Set(hash.None) }
func (f *noFiles) Features() *fs.Features   { return f.features }

func (f *noFiles) List(context.Context, string) (fs.DirEntries, error) { return nil, errNoFiles }

func (f *noFiles) NewObject(context.Context, string) (fs.Object, error) { return nil, errNoFiles }

func (f *noFiles) Put(context.Context, io.Reader, fs.ObjectInfo, ...fs.OpenOption) (fs.Object, error) {
	return nil, errNoFiles
}

func (f *noFiles) Mkdir(context.Context, string) error { return errNoFiles }

func (f *noFiles) Rmdir(context.Context, string) error { return errNoFiles }
