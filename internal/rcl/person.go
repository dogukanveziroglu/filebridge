package rcl

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net"
	"reflect"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/rcl/way"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/backend/sftp"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/lib/env"
	"github.com/rclone/rclone/lib/pacer"
	"golang.org/x/crypto/ssh"
)

// This file is about SSH servers that want something at the sign-in that only a person has, such as a one-time code or a yes on a phone.
// rclone signs in again for everything that it does at the same time, and would send the password as the code. So the engine signs in to such
// a server once, with somebody who is there, and rclone gets channels in that connection. See docs/design/engine.md, section 5.

// asksPerson reports whether the server of a connection is known to want an answer of a person. That is so as soon as it has asked once, and
// ends when it lets somebody in without a question.
func (r *Runtime) asksPerson(c store.Connection) bool {
	if asks, isUnsaved := r.asking.Load(c.ID); isUnsaved {
		return asks == true
	}
	return c.Options[store.AsksOption] != ""
}

// setAsks notes what is known about that. A connection that is gone needs no note, and one that cannot be saved keeps it in memory.
func (r *Runtime) setAsks(id string, asks bool) {
	r.asking.Store(id, asks)
	var err error
	if asks {
		err = r.store.SetOption(id, store.AsksOption, "true")
	} else {
		err = r.store.DeleteOption(id, store.AsksOption)
	}
	if err == nil || wire.CodeOf(err) == wire.CodeNotFound {
		r.asking.Delete(id)
	}
}

// saved returns the connection that rclone opens under a name, to which it adds a suffix in braces for changed options.
func (r *Runtime) saved(remote string) (store.Connection, bool) {
	id, _, _ := strings.Cut(remote, "{")
	c, err := r.store.Connection(id)
	return c, err == nil
}

// openInside makes sure that somebody has signed in to the server of a connection, and changes the managed options so that rclone gets channels
// in that one connection. Nothing of them is for the server itself: rclone talks to this process, with a password that is only for that.
func (r *Runtime) openInside(ctx context.Context, o *opening, c store.Connection, managed configmap.Simple) error {
	server, err := newSSHServer(configmap.Simple(c.Options))
	if err != nil {
		return err
	}
	over, _, err := r.signInOver(ctx, o, c.ID)
	if err != nil {
		return asTarget(err, c.ID)
	}
	access, err := over.Inside()
	if err != nil {
		return err
	}
	password, err := obscure.Obscure(access.Password)
	if err != nil {
		return err
	}
	o.addInside(inside{server, over})
	maps.Copy(managed, configmap.Simple{"socks_proxy": access.Proxy, "http_proxy": "", "host_keys": access.HostKey, "pass": password, "key_use_agent": "false"})
	for _, name := range []string{"key_file", "key_pem", "key_file_pass", "pubkey", "pubkey_file"} {
		managed[name] = ""
	}
	return nil
}

// inside is a server in whose one connection rclone has its channels.
type inside struct {
	server sshServer
	over   *way.Way
}

func (o *opening) addInside(i inside) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.insides = append(o.insides, i)
}

// failure returns why the last connection to the server has failed.
func (i inside) failure(since time.Time) error {
	return i.over.Failure(net.JoinHostPort(strings.Trim(i.server.Host, "[]"), i.server.Port), since)
}

// asTarget changes the words of an error about a server that nobody goes through: people want the files of that one.
func asTarget(err error, id string) error {
	var known *wire.Error
	if err = mapError(err); !errors.As(err, &known) || known.Details == nil || known.Details.Connection != id {
		return err
	}
	return known.WithMessage(strings.ReplaceAll(known.Message, "the jump server ", "the server "))
}

// asksError is the answer to whoever has nobody at hand. question is what the server has asked last, or "".
func (r *Runtime) asksError(c store.Connection, question string) error {
	return &way.Error{Server: way.Server{ID: c.ID, Label: r.nameOf(c)}, Kind: way.Asks, About: c.ID, Asked: question, Err: way.ErrAsks}
}

// newlyAsked returns the error for a connection whose server has just asked rclone something that only a person can answer. From now on, the
// backends of that are of no use: they would ask again for each connection.
func (r *Runtime) newlyAsked(err error, openings []*opening) error {
	if !errors.Is(err, way.ErrAsks) || errors.As(err, new(*way.Error)) {
		return nil
	}
	for _, o := range openings {
		o.mu.Lock()
		asked, question := o.asked, o.question
		o.mu.Unlock()
		if asked == "" {
			continue
		}
		r.retireIf(func(other *opening) bool { return other == o || other.id == asked || other.refersTo(asked) })
		if c, isSaved := r.saved(asked); isSaved {
			return notAbout(mapError(r.asksError(c, question)), o.id)
		}
	}
	return nil
}

// newSFTP is NewFs of the sftp backend of rclone (backend/sftp/sftp.go), but for the questions of a server: rclone answers each of them with the
// password. All else is as there, and a server sees the same. A test compares both.
func newSFTP(original newFsFunc) newFsFunc {
	return func(ctx context.Context, name, root string, m configmap.Mapper) (fs.Fs, error) {
		r, o := active.Load(), &opening{}
		if r == nil {
			return nil, errStopping
		}
		if found, isOurs := r.openings.Load(fs.GetConfig(ctx)); isOurs {
			o = found.(*opening)
		}
		opt := new(sftp.Options)
		if err := configstruct.Set(m, opt); err != nil {
			return nil, err
		}
		// The policy refuses all of these but the last one, for which there is no form.
		if len(opt.SSH) > 0 || opt.UseInsecureCipher || opt.Ciphers != nil || opt.KeyExchange != nil || opt.MACs != nil || len(opt.HostKeys) != 1 {
			return original(ctx, name, root, m)
		}
		keyType, encoded, _ := strings.Cut(opt.HostKeys[0], " ")
		trusted, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return original(ctx, name, root, m)
		}
		options := map[string]string{}
		for _, name := range forAWay {
			if value, found := m.Get(name); found && value != "" {
				options[name] = value
			}
		}
		id, _, _ := strings.Cut(name, "{")
		methods, next, err := way.Login(options, func(question string) {
			o.mu.Lock()
			o.asked, o.question = id, question
			o.mu.Unlock()
			r.setAsks(id, true)
		})
		if err != nil {
			return nil, err
		}
		ci := fs.GetConfig(ctx)
		f := &sftp.Fs{}
		private := reflect.ValueOf(f).Elem()
		*(**fs.ConfigInfo)(private.FieldByName("ci").Addr().UnsafePointer()) = ci
		*(**pacer.TokenDispenser)(private.FieldByName("tokens").Addr().UnsafePointer()) = pacer.NewTokenDispenser(opt.Connections)
		opt.Port, opt.User = cmp.Or(opt.Port, "22"), cmp.Or(opt.User, env.CurrentUser())
		config := &ssh.ClientConfig{
			User:              opt.User,
			Auth:              methods,
			AuthCallback:      next,
			Timeout:           time.Duration(ci.ConnectTimeout),
			ClientVersion:     sshVersion(ctx),
			HostKeyAlgorithms: pinnedAlgorithms(keyType),
			HostKeyCallback: func(host string, _ net.Addr, key ssh.PublicKey) error {
				if string(key.Marshal()) == string(trusted) {
					return nil
				}
				return fserrors.NoLowLevelRetryError(fmt.Errorf("sftp: host key mismatch for %s: server offered %s key with fingerprint %s", host, key.Type(), ssh.FingerprintSHA256(key)))
			},
		}
		return sftp.NewFsWithConnection(ctx, f, name, root, m, opt, config)
	}
}

// pinnedAlgorithms returns the algorithms for a key of one type, as rclone does.
func pinnedAlgorithms(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSA}
	}
	return []string{keyType}
}
