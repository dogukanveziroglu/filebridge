package rcl

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/rclone/rclone/lib/env"
)

type newFsFunc = func(ctx context.Context, name, root string, m configmap.Mapper) (fs.Fs, error)

// installGuard puts the guard in front of every backend. Every way to a backend passes
// through the NewFs field of its registry entry, also from wrappers and for remotes
// that are defined inline.
func installGuard() {
	provider := make(map[string]string) // by alias
	for _, ri := range fs.Registry {
		for _, alias := range ri.Aliases {
			if ri.Name != alias { // the entry of an alias lists itself
				provider[alias] = ri.Name
			}
		}
	}
	for _, ri := range fs.Registry {
		name, isAlias := provider[ri.Name]
		if !isAlias {
			name = ri.Name
		}
		original := ri.NewFs
		ri.NewFs = func(ctx context.Context, remote, root string, m configmap.Mapper) (fs.Fs, error) {
			r := active.Load()
			if r == nil {
				return nil, errStopping
			}
			return r.guard(ctx, name, ri.Options, original, remote, root, m)
		}
	}
}

// protonAccount is the Proton Drive account that this process has opened. rclone keeps the sign-in of
// this provider in package variables (backend/protondrive/protondrive.go:53). With two accounts, it
// would save the renewed sign-in of one in the connection of the other.
var protonAccount struct {
	mu   sync.Mutex // held while a connection is opened, because that changes the variables
	name string
}

// guard checks a backend that is about to be opened, sets the options that only the
// engine may set, and opens it. See docs/design/engine.md, section 4.
func (r *Runtime) guard(ctx context.Context, provider string, options fs.Options, original newFsFunc, remote, root string, m configmap.Mapper) (fs.Fs, error) {
	// Backends opened outside of our table have no opening. All rules hold for them too.
	o := &opening{}
	found, isOurs := r.openings.Load(fs.GetConfig(ctx))
	if isOurs {
		o = found.(*opening)
	}
	isTop := o.saw(remote) && isOurs
	managed, err := r.check(ctx, o, provider, options, m)
	if err != nil {
		o.refuse(err)
		return nil, err
	}
	// Not below a wrapper: ownPath sees only the wrapper, and could not look after the paths.
	if isTop && options.Get("encoding") != nil {
		root, managed = o.setNames(provider, root, managedMapper{m, managed})
	}
	if provider == "protondrive" {
		account, _ := m.Get("username")
		protonAccount.mu.Lock()
		defer protonAccount.mu.Unlock()
		if open := protonAccount.name; open != "" && !strings.EqualFold(open, account) {
			refused := wire.Errorf(wire.CodeOptionDenied, "only one Proton Drive account can be used at a time, and another one has been in use since the engine started; restart the engine to use this one").WithField("username")
			o.refuse(refused)
			return nil, refused
		}
		defer func() {
			if err == nil || err == fs.ErrorIsFile {
				protonAccount.name = account
			}
		}()
	}
	var f fs.Fs
	// Union and combine open their members in new goroutines, where a fatal error would
	// end the process. A job of its own for each backend turns it into an error.
	err = runNestedJob(ctx, func(ctx context.Context) (err error) {
		explicit, _ := m.Get("explicit_tls")
		if on, _ := strconv.ParseBool(explicit); on && provider == "ftp" {
			// When rclone tries to connect once more, it encrypts from the first byte, which such a server does not understand.
			// And nobody would learn why the first try has failed.
			var ci *fs.ConfigInfo
			ctx, ci = fs.AddConfig(ctx)
			ci.LowLevelRetries = 1
		}
		f, err = original(ctx, remote, root, managedMapper{m, managed})
		if provider == "webdav" {
			err = digestAtTheRoot(ctx, err, root, managedMapper{m, managed})
		}
		if err == nil || err == fs.ErrorIsFile {
			if watchErr := watchLists(provider, f); watchErr != nil {
				return watchErr
			}
		}
		return err
	})
	if err != nil && err != fs.ErrorIsFile {
		return nil, err
	}
	o.add(f)
	if provider == "compress" && newBackend(o, f).IsDirect() {
		// If an upload fails because somebody else has just taken the name, this backend deletes
		// the object under the name, which is not its own (backend/compress/compress.go:704,
		// gzip_handler.go:176).
		refused := wire.Errorf(wire.CodeOptionDenied, "compress is not allowed on top of a connection where files get their final name at once, such as an object store, because rclone could delete a file of somebody else there").WithField("remote")
		o.refuse(refused)
		return nil, refused
	}
	return f, err
}

// setNames decides how the connection writes names. It returns its root in that form, and the
// options that the engine sets.
func (o *opening) setNames(provider, root string, m managedMapper) (string, configmap.Simple) {
	value, _ := m.Get("encoding")
	var chosen encoder.MultiEncoder
	if value != "" && chosen.Set(value) != nil {
		return root, m.managed // the backend says what is wrong with it
	}
	encoding := ownEncoding(provider, chosen)
	slash := slashIn(provider, encoding)
	if encoding == encoder.EncodeRaw && slash == realSlash {
		managed := configmap.Simple{"encoding": encoding.String()}
		maps.Copy(managed, m.managed)
		root, m.managed = rootPath(root), managed
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.slash = slash
	return root, m.managed
}

// managedMapper answers with the engine's values first.
type managedMapper struct {
	configmap.Mapper
	managed configmap.Simple
}

func (m managedMapper) Get(key string) (string, bool) {
	if value, ok := m.managed[key]; ok {
		return value, true
	}
	return m.Mapper.Get(key)
}

// check applies the policy to the options of a backend and returns the values that the
// engine sets itself.
func (r *Runtime) check(ctx context.Context, o *opening, provider string, options fs.Options, m configmap.Mapper) (configmap.Simple, error) {
	// rclone has applied these to the context already, but nothing has used it yet.
	for _, global := range fs.ConfigOptionsInfo {
		for _, name := range []string{"global." + global.Name, "override." + global.Name} {
			if _, found := m.Get(name); found {
				return nil, wire.Errorf(wire.CodeOptionDenied, "the option %s is not allowed", name).WithField(name)
			}
		}
	}

	values, set := make(map[string]string, len(options)), make(map[string]string)
	for _, option := range options {
		values[option.Name], _ = m.Get(option.Name)
		if isSet(m, option.Name) {
			set[option.Name] = values[option.Name]
		}
	}
	r.learnAll(provider, set)
	for _, option := range options {
		value, isSet := set[option.Name]
		if !isSet {
			continue
		}
		described := describe(provider, option)
		// Whether a reference is allowed is decided when a connection is created. The
		// backend it points to passes through the guard itself.
		if policy.Classify(described) == policy.Reference {
			continue
		}
		if err := policy.CheckOption(described, value); err != nil {
			return nil, err
		}
	}
	if err := policy.CheckTransport(provider, values); err != nil {
		return nil, err
	}
	if file := values["service_account_file"]; file != "" {
		// If it cannot be read, the backend says so.
		if key, err := os.ReadFile(env.ShellExpand(file)); err == nil {
			if err := policy.CheckGoogleKey("service_account_file", key); err != nil {
				return nil, err
			}
		}
	}
	if reason := gap(provider, values); reason != "" {
		o.addGap(reason)
	}

	switch provider {
	case "sftp":
		return r.checkSSH(ctx, o, m)
	case "ftp":
		encoding, err := keepInside(values["encoding"], encoder.EncodeSlash|encoder.EncodeDot)
		// It would read the password from the standard input of the engine.
		managed := configmap.Simple{"ask_password": "false", "encoding": encoding}
		var wait fs.Duration
		if wait.Set(values["shut_timeout"]) == nil && (wait <= 0 || wait == fs.DurationOff) {
			// Without an end, the time limit of the last command would still hold, and the answer to a long upload would come too late.
			managed["shut_timeout"] = "8760h"
		}
		return managed, err
	case "smb":
		encoding, err := keepInside(values["encoding"], encoder.EncodeSlash|encoder.EncodeBackSlash|encoder.EncodeDot)
		return configmap.Simple{"encoding": encoding}, err
	case "crypt":
		// Otherwise names that cannot be decrypted are left out without an error.
		return configmap.Simple{"strict_names": "true"}, nil
	case "cache":
		// The defaults were computed before we could set the cache folder.
		dir := filepath.Join(r.cacheDir, "cache-backend")
		return configmap.Simple{"db_path": dir, "chunk_path": dir, "tmp_upload_path": ""}, nil
	case "s3":
		// With the first option, rclone does not ask about a new object after the upload and makes
		// up what it looks like, so that nobody can recognise it later. The engine asks anyway, so
		// nothing would be saved. With the second one, every name seems to be taken by a file.
		return configmap.Simple{"no_head": "false", "no_head_object": "false"}, nil
	case "azureblob":
		return configmap.Simple{"no_head_object": "false"}, nil
	}
	return nil, nil
}

// keepInside adds to a value of the option "encoding" what rclone needs to tell a separator in
// a path from the same character in a name. Without it, a path can leave the root of the
// connection: for smb a backslash separates too, and for ftp a slash at the start means the
// root of the server.
func keepInside(value string, separators encoder.MultiEncoder) (string, error) {
	var encoding encoder.MultiEncoder
	if err := encoding.Set(value); err != nil {
		return "", wire.Errorf(wire.CodeOptionInvalid, "%w", err).WithField("encoding")
	}
	return (encoding | separators).String(), nil
}

// checkSSH makes sure that the user trusts the server, and pins its key.
func (r *Runtime) checkSSH(ctx context.Context, o *opening, m configmap.Mapper) (configmap.Simple, error) {
	server, err := newSSHServer(m)
	if err != nil {
		return nil, err
	}
	o.addServer(server)
	key, err := r.keys.trusted(ctx, server)
	if err != nil {
		return nil, err
	}
	return configmap.Simple{
		"host":                server.Host,
		"host_keys":           key.Type + " " + key.Key,
		"known_hosts_file":    "",
		"host_key_algorithms": "",
		"pin_host_key":        "false",
		"ask_password":        "false",
	}, nil
}

func describe(provider string, o fs.Option) policy.Option {
	return policy.Option{Provider: provider, Name: o.Name, IsPassword: o.IsPassword, Sensitive: o.Sensitive}
}

// isSet reports whether an option has a value that is not just its default.
func isSet(m configmap.Mapper, name string) bool {
	full, ok := m.(*configmap.Map)
	if !ok {
		_, ok = m.Get(name)
		return ok
	}
	_, ok = full.GetPriority(name, configmap.PriorityConfig)
	return ok
}

// learnAll tells the redactor about the secrets in all options that are set.
func (r *Runtime) learnAll(provider string, options map[string]string) {
	var secrets []string
	for name, value := range options {
		secrets = append(secrets, r.learn(provider, name, value)...)
	}
	// HTTP sends a name and a secret together, in base64. The name can be empty, and which
	// option it is depends on the backend. Some send the secret as the name.
	var logins []string
	for _, secret := range secrets {
		logins = append(logins, basicAuth("", secret), basicAuth(secret, ""))
		for _, name := range options {
			logins = append(logins, basicAuth(name, secret))
		}
	}
	r.redactor.Add(logins...)
}

func basicAuth(user, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}

// learn tells the redactor about the secrets in an option, also about those that are only
// a part of the value, and returns them.
func (r *Runtime) learn(provider, name, value string) []string {
	// Backends also store values that are in no form, such as session keys.
	option := fs.Option{Name: name, Sensitive: true}
	if ri, err := fs.Find(provider); err == nil {
		if known := ri.Options.Get(name); known != nil {
			option = *known
		}
	}
	var secrets []string
	switch policy.Classify(describe(provider, option)) {
	case policy.URL:
		_, password := policy.SplitURL(value)
		secrets = append(secrets, password)
		if u, err := url.Parse(value); err == nil && password != "" {
			r.redactor.Add(basicAuth(u.User.Username(), password))
		}
	case policy.Secret:
		secrets = append(secrets, value)
		if plain, err := obscure.Reveal(value); option.IsPassword && err == nil {
			secrets = append(secrets, plain)
		}
		secrets = append(secrets, partsOfSecret(name, value)...)
	}
	r.redactor.Add(secrets...)
	return secrets
}

// partsOfSecret returns what a backend takes out of a secret option and sends by itself.
func partsOfSecret(name, value string) []string {
	var parts []string
	switch name {
	case "headers":
		var headers fs.CommaSepList // a name, its value, the next name and so on
		if headers.Set(value) != nil {
			return nil
		}
		for i := 1; i < len(headers); i += 2 {
			// Go sends both without the spaces around them.
			header, value := strings.ToLower(strings.TrimSpace(headers[i-1])), strings.TrimSpace(headers[i])
			if _, err := strconv.ParseBool(value); err == nil {
				continue // a switch; hiding "true" everywhere would spoil the log
			}
			parts = append(parts, value)
			scheme, credentials, _ := strings.Cut(value, " ")
			credentials = strings.TrimSpace(credentials)
			switch scheme = strings.ToLower(scheme); {
			case scheme == "basic":
				login, _ := base64.RawStdEncoding.DecodeString(strings.TrimRight(credentials, "="))
				name, password, _ := strings.Cut(string(login), ":")
				parts = append(parts, credentials, cmp.Or(password, name)) // some send a key as the name
			case scheme == "bearer", scheme == "token", strings.Contains(header, "auth"):
				parts = append(parts, credentials)
			}
			if header == "cookie" {
				// http.ParseCookie refuses the whole header for one part that is not correct.
				for cookie := range strings.SplitSeq(value, ";") {
					_, secret, _ := strings.Cut(cookie, "=")
					parts = append(parts, strings.Trim(secret, ` "`))
				}
			}
		}
	case "sas_url", "connection_string":
		for part := range strings.FieldsFuncSeq(value, func(r rune) bool { return strings.ContainsRune("?&;", r) }) {
			// In a connection string, the first parameter of a signature follows this name.
			part = strings.TrimPrefix(part, "SharedAccessSignature=")
			if key, value, _ := strings.Cut(part, "="); key == "sig" || key == "AccountKey" {
				// The redactor looks at unescaped text.
				if plain, err := url.PathUnescape(value); err == nil {
					value = plain
				}
				parts = append(parts, value)
			}
		}
	default:
		// An OAuth token is stored as JSON, but used and logged by its parts.
		var token struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
			ID      string `json:"id_token"`
		}
		if json.Unmarshal([]byte(value), &token) == nil {
			parts = append(parts, token.Access, token.Refresh, token.ID)
		}
	}
	return parts
}
