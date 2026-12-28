package rcl

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/redact"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
)

// Adopt is for options that rclone has written elsewhere and that are saved as they stand. rclone's
// own set-up must not run on them: it would obscure the passwords once more, and ask for a sign-in
// that is there already. redactor learns the secrets, but not how HTTP sends them: that would be a text
// for each pair of options, and the guard learns them when the connection opens. The result names the
// passwords that are not in rclone's obscured form, so that nobody can read them. Only the switches in options get another form, see
// withSwitches.
func (r *Runtime) Adopt(typ string, options map[string]string, redactor *redact.Redactor) (unreadable []string) {
	ri, err := fs.Find(typ)
	if err != nil {
		return nil
	}
	maps.Copy(options, withSwitches(typ, options))
	other := Runtime{redactor: redactor}
	for name, value := range options {
		o := ri.Options.Get(name)
		if o == nil {
			continue
		}
		other.learn(ri.Name, name, value)
		if o.IsPassword && value != "" {
			if _, err := obscure.Reveal(value); err != nil {
				unreadable = append(unreadable, name)
			}
		}
	}
	slices.Sort(unreadable)
	return unreadable
}

// IsEmptySecret reports whether a password in rclone's obscured form is an empty one. For an encrypted folder that is a key which everybody
// knows.
func (r *Runtime) IsEmptySecret(typ, name, value string) bool {
	ri, err := fs.Find(typ)
	if err != nil || ri.Options.Get(name) == nil || !ri.Options.Get(name).IsPassword || value == "" {
		return false
	}
	plain, err := obscure.Reveal(value)
	return err == nil && plain == ""
}

// OtherSecrets returns the names of the secrets in which two connections of one type differ. Those that one of
// them lacks do not count, and neither do those of a session.
func (r *Runtime) OtherSecrets(typ string, one, other map[string]string) (names []string) {
	ri, err := fs.Find(typ)
	if err != nil {
		return nil
	}
	for name, a := range one {
		b := other[name]
		o := ri.Options.Get(name)
		if o == nil || a == "" || b == "" || policy.WrittenBack(ri.Name, name) == policy.Passing || policy.Classify(describe(ri.Name, *o)) != policy.Secret {
			continue
		}
		if whatCounts(o, a) != whatCounts(o, b) {
			names = append(names, name)
		}
	}
	return names
}

// whatCounts returns the part of a secret that stays the same: an obscured password looks different
// each time, and the rest of a token changes every hour.
func whatCounts(o *fs.Option, value string) string {
	if o.IsPassword {
		if plain, err := obscure.Reveal(value); err == nil {
			return plain
		}
	}
	var token struct {
		Refresh string `json:"refresh_token"`
	}
	if json.Unmarshal([]byte(value), &token) == nil && token.Refresh != "" {
		return token.Refresh
	}
	return value
}

// ServerAddress returns the address under which the store has the key of the SSH server that the
// options of an sftp connection lead to.
func (r *Runtime) ServerAddress(options map[string]string) (string, error) {
	server, err := newSSHServer(configmap.Simple(options))
	return server.address, err
}

// KeysAdded is for keys that the user has approved in another way than with Answer. An open question
// about such a server is over.
func (r *Runtime) KeysAdded(addresses []string) {
	for _, address := range addresses {
		r.keys.settle(address)
	}
}
