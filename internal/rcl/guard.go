package rcl

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/policy"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/lib/encoder"
	"github.com/rclone/rclone/lib/env"
	"github.com/rclone/rclone/lib/oauthutil"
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
		if name == "sftp" {
			original = newSFTP(original)
		}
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
	isFirst, ok := o.saw(remote, provider)
	if !ok {
		o.refuse(errNested)
		return nil, errNested
	}
	isTop := isFirst && isOurs
	access := r.config.newAccess(remote, options, m)
	access.provider = provider
	o.addAccess(access)
	managed, err := r.check(ctx, o, provider, options, m)
	if c, isSaved := r.saved(remote); err == nil && provider == "sftp" && isSaved && r.asksPerson(c) {
		err = r.openInside(ctx, o, c, managed)
	}
	if provider == "google cloud storage" && managed["token"] != "" {
		// The first read belongs to the check. Later reads must still see renewals and respect a change of sign-in.
		access.firstToken = managed["token"]
		delete(managed, "token")
	}
	if err == nil {
		err = access.fits()
	}
	_, isRead := r.builtByRclone(remote)
	if err == nil && provider == "crypt" && isRead {
		managed["strict_names"] = "false" // or rclone would refuse the whole folder for the name of our trash; see overlay.go for the others
	}
	if err == nil && provider == "local" {
		value, _ := access.get("encoding", m) // the one that the backend gets
		own, below, wrong := encodingsOf(provider, value)
		folder := root // which the user has typed as it is on the disk
		switch {
		case !isTop:
			folder, managed, err = folderOf(root, below), configmap.Simple{"encoding": below.String()}, wrong
		case wrong == nil && own != localEncoding: // else see setNames
			folder = folderOf(root, own)
		}
		if err == nil {
			err = r.mayOpenFolder(folder)
		}
	}
	if err == nil && provider == onlyAWay {
		_, _, err = r.signInOver(ctx, o, remote)
	}
	if err != nil {
		o.refuse(err)
		return nil, err
	}
	// Not below a wrapper: ownPath sees only the wrapper, and could not look after the paths.
	if isTop && options.Get("encoding") != nil {
		root, managed = o.setNames(provider, root, managedMapper{m, managed, access})
	}
	seen := managedMapper{m, managed, access} // what the backend gets, also if the user changes the connection at this moment
	if provider == "protondrive" {
		account, _ := seen.Get("username")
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
	id, _, _ := strings.Cut(remote, "{") // see opening.saw
	servers := tlsServers(provider, id, seen)
	o.addTLSServers(servers)
	accepts := r.certificates.acceptedAt(servers)
	if provider == "s3" {
		downloads, _ := seen.Get("download_url")
		o.addDownloads(downloads)
	}
	var f fs.Fs
	var trusted seenAt
	open := func(managed configmap.Simple) (err error) {
		// Union and combine open their members in new goroutines, where a fatal error would
		// end the process. A job of its own for each backend turns it into an error.
		err = runNestedJob(ctx, func(ctx context.Context) (err error) {
			explicit, _ := seen.Get("explicit_tls")
			// When rclone tries to connect once more over FTP, it encrypts from the first byte, which such a server does not understand. And
			// nobody would learn why the first try has failed. Over SMB, it would send a wrong password again, and Windows and many a NAS lock an
			// account after ten of them. Whoever has asked for the work tries again, but not after a refusal.
			if on, _ := strconv.ParseBool(explicit); on && provider == "ftp" || provider == "smb" {
				var ci *fs.ConfigInfo
				ctx, ci = fs.AddConfig(ctx)
				ci.LowLevelRetries = 1
			}
			m := managedMapper{m, managed, access}
			switch {
			case slices.Contains(sharesTransport, provider):
				change := func(t *http.Transport) {
					if accepts.put(t); len(accepts.certificates) == 0 {
						trusted.watch(t.TLSClientConfig)
					}
				}
				err = withOwnTransport(ctx, change, func(ctx context.Context) error {
					f, err = original(ctx, remote, root, m)
					return err
				})
			case len(accepts.certificates) > 0, provider == "s3" && len(servers) > 0, provider == "webdav" && root != "": // see findIn
				f, err = accepts.openWith(ctx, provider, root, func(root string) (fs.Fs, error) { return original(ctx, remote, root, m) })
			default:
				f, err = original(ctx, remote, root, m)
			}
			if provider == "webdav" {
				err = digestAtTheRoot(ctx, err, root, m, accepts.put)
			}
			if err == nil || err == fs.ErrorIsFile {
				r.certificates.watchTrust(f, servers)
				r.paceRequests(o, provider, f)
				if watchErr := watchLists(provider, f); watchErr != nil {
					return watchErr
				}
				listInParts(f)
			}
			return err
		})
		return err
	}
	certificate := ""
	if provider == "sftp" {
		certificate = usedCertificate(seen)
	}
	shows, err := r.signInWith(certificate, managed, open)
	if shows && err == nil {
		o.showCertificate()
	}
	if token, _ := seen.Get("auth_token"); provider == "seafile" && token != "" && errors.Is(err, fs.ErrorPermissionDenied) {
		// rclone makes the same error of 401 and 403. These are the first requests with a token that can be old. A password has been
		// taken before them, so there it has to be the library or the folder that is forbidden.
		return nil, signInEnded(err, "", withPassword, []*opening{o})
	}
	if err == fs.ErrorIsFile && provider == "http" {
		if err := hasAnswered(ctx, f); err != nil {
			return nil, err
		}
	}
	if asked := r.newlyAsked(err, []*opening{o}); asked != nil {
		o.refuse(asked)
		return nil, asked
	}
	if err != nil && err != fs.ErrorIsFile {
		return nil, err
	}
	o.add(f)
	for _, server := range servers {
		if shown := trusted.at(server); shown != nil {
			r.certificates.trusts(server, shown)
		}
	}
	if provider == "sftp" {
		r.ways.Forgive(remote) // whoever has repaired the sign-in at the server itself has not changed the connection
	}
	if provider == "compress" && !isRead && newBackend(o, f).IsDirect() {
		// If an upload fails because somebody else has just taken the name, this backend deletes
		// the object under the name, which is not its own (backend/compress/compress.go:704,
		// gzip_handler.go:176). Through one that is built on another one, the engine only reads.
		refused := wire.Errorf(wire.CodeOptionDenied, "compress is not allowed on top of a connection where files get their final name at once, such as an object store, because rclone could delete a file of somebody else there").WithField("remote")
		o.refuse(refused)
		return nil, refused
	}
	return f, err
}

// signInWith opens a connection to an SSH server, and once more if the server refuses the certificate of its key. shows says
// whether it was opened with the certificate.
//
// ssh offers the key itself too, and rclone only the certificate, so a server that knows nothing but the key would refuse the
// sign-in. This tries one after the other. It begins with what the server has taken the last time, because some servers shut a
// computer out for a while after a few refusals. For the same reason only one opening tries at a time: a union opens all its folders
// at once, and each would show a certificate that is refused.
//
// certificate is the one of usedCertificate, and managed are the options that the engine sets, also those for the key alone.
func (r *Runtime) signInWith(certificate string, managed configmap.Simple, open func(managed configmap.Simple) error) (shows bool, err error) {
	if certificate == "" {
		return false, open(managed)
	}
	found, _ := r.certificateTries.LoadOrStore(certificate, make(chan struct{}, 1))
	turn := found.(chan struct{})
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-time.After(r.limits.certificate):
		r.certificateTries.CompareAndDelete(certificate, found) // or every opening would wait until rclone gives up the one that hangs
	}
	isRefused, _ := r.refusedCertificates.Load(certificate)
	shows = isRefused != true
	with := map[bool]configmap.Simple{true: managed, false: withoutCertificate(managed)}
	err = open(with[shows])
	if !isAboutKey(err) {
		return shows, err
	}
	again := open(withoutPassword(with[!shows], err)) // and never a third time
	if again == nil || again == fs.ErrorIsFile {
		r.refusedCertificates.Store(certificate, shows)
		shows = !shows
	}
	if again == nil || !isSignInFailure(again) {
		return shows, again
	}
	return shows, err
}

// usedCertificate returns the server, the user and the certificate that an SSH connection shows in place of its key, or "" if it
// shows none.
func usedCertificate(m configmap.Getter) string {
	get := func(name string) string {
		value, _ := m.Get(name)
		return value
	}
	usesAgent, _ := strconv.ParseBool(get("key_use_agent"))
	hasKey := get("key_pem") != "" || get("key_file") != "" && !usesAgent
	certificate := get("pubkey_file") + get("pubkey")
	if !hasKey || certificate == "" {
		return "" // rclone does not look at it then
	}
	return strings.Join([]string{get(jumpOption), get("host"), get("port"), get("user"), certificate}, "\n")
}

func withoutCertificate(managed configmap.Simple) configmap.Simple {
	alone := configmap.Simple{"pubkey_file": "", "pubkey": ""}
	maps.Copy(alone, managed)
	return alone
}

// isAboutKey reports whether an SSH server has refused a key or its certificate, or nobody can use the certificate.
func isAboutKey(err error) bool {
	if err == nil {
		return false
	}
	return isUnusableCertificate(err) || hadTooManyTries(err) || strings.Contains(triedAtSSH(err), "publickey")
}

// triedAtSSH returns the ways to sign in that an SSH server has refused.
func triedAtSSH(err error) string {
	const before = "ssh: unable to authenticate, attempted methods ["
	return strings.TrimPrefix(said(err, before), before)
}

// withoutPassword leaves the password out if the server has refused it too. Some servers lock an account after a few wrong ones.
func withoutPassword(managed configmap.Simple, refused error) configmap.Simple {
	if !hadTooManyTries(refused) && !triedPassword(refused) {
		return managed
	}
	keyOnly := configmap.Simple{"pass": ""}
	maps.Copy(keyOnly, managed)
	return keyOnly
}

// triedPassword reports whether an SSH server has refused a password.
func triedPassword(err error) bool {
	tried := triedAtSSH(err)
	return strings.Contains(tried, "password") || strings.Contains(tried, "keyboard-interactive")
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

// managedMapper answers with the engine's values first, and lets a backend write only as long as its sign-in counts.
type managedMapper struct {
	configmap.Mapper
	managed configmap.Simple
	access  *access
}

func (m managedMapper) Get(key string) (string, bool) {
	if value, ok := m.managed[key]; ok {
		return value, true
	}
	return m.access.get(key, m.Mapper)
}

func (m managedMapper) Set(key, value string) { m.access.set(key, value, m.Mapper) }

// checkOptions applies the policy to the options of a backend, and returns the values with which it would open.
func (r *Runtime) checkOptions(provider string, options fs.Options, m configmap.Mapper) (map[string]string, error) {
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
		if err := r.mayOpenFile(provider, option, value); err != nil {
			return nil, err
		}
	}
	if err := policy.CheckTransport(provider, values); err != nil {
		return nil, err
	}
	if file := values["service_account_file"]; file != "" {
		key, err := os.ReadFile(env.ShellExpand(file))
		if err == nil {
			if err := policy.CheckGoogleKey("service_account_file", key); err != nil {
				return nil, err
			}
		}
		if provider == "google cloud storage" && !policy.StaysAtService(provider, values) && values["service_account_credentials"] == "" {
			// Without a key, rclone tries anonymous, then env_auth, then access_token. A file read error stops it in every case.
			if err != nil {
				return nil, wire.Errorf(wire.CodeOptionInvalid, "cannot read the file in service_account_file").WithField("service_account_file")
			}
			anonymous, _ := strconv.ParseBool(values["anonymous"])
			fromEnv, _ := strconv.ParseBool(values["env_auth"])
			asProgram, _ := strconv.ParseBool(values["client_credentials"]) // then it never asks for the account of this computer
			if len(key) == 0 && !anonymous && (fromEnv || values["access_token"] == "" && !asProgram && !isToken(values["token"])) {
				return nil, wire.Errorf(wire.CodeOptionInvalid, "the file in service_account_file is empty").WithField("service_account_file")
			}
			values["service_account_credentials"] = string(key)
		}
	}
	return values, nil
}

// mayOpenFile asks Config.MayOpen and MayName for the value of an option, if that is the path of a file. Every opening comes here, right before
// rclone or the engine reads the file, and every setup.
func (r *Runtime) mayOpenFile(provider string, option fs.Option, value string) error {
	if value == "" || policy.Classify(describe(provider, option)) != policy.File {
		return nil
	}
	file := fileOf(provider, option.Name, value)
	if r.mayOpen != nil {
		if err := r.mayOpen(file); err != nil {
			return wire.AboutField(err, option.Name)
		}
	}
	if r.MayName == nil {
		return nil
	}
	err := r.MayName(file)
	if refused, ok := errors.AsType[*wire.Error](err); ok {
		return wire.Errorf(wire.CodeOptionDenied, "the option %s cannot name this file: %s", option.Name, refused.Message).WithField(option.Name)
	}
	return err
}

// fileOf returns the path that rclone opens for the value of an option. Each backend has its own way to read one, and another file must not be
// checked than the one that is read.
func fileOf(provider, name, value string) string {
	switch {
	case provider == "oracleobjectstorage":
		return fileOfOracle(value)
	case name == "unix_socket":
		return value
	case name == "kerberos_ccache": // it can also be written as FILE:/path or DIR:/folder
		if kind, rest, _ := strings.Cut(value, ":"); kind == "FILE" || kind == "DIR" {
			return rest
		}
		return value
	}
	return env.ShellExpand(value)
}

// fileOfOracle is expandPath of backend/oracleobjectstorage/client.go, but for a ~ alone, with which that one crashes. It knows no variables, and
// takes a .. out before the system sees it.
func fileOfOracle(value string) string {
	value = path.Clean(value)
	rest, isBelowHome := strings.CutPrefix(value, "~")
	if !isBelowHome {
		return value
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return value
	}
	return path.Join(home, rest[min(1, len(rest)):])
}

// mayRead asks for all files of the options of a setup. Some providers read one before a backend is opened, and only
// then the guard would come.
func (r *Runtime) mayRead(provider *fs.RegInfo, typed map[string]any) error {
	for _, option := range provider.Options {
		value, _ := typed[option.Name].(string)
		if err := r.mayOpenFile(provider.Name, option, value); err != nil {
			return err
		}
	}
	return nil
}

// mayOpenFolder asks Config.MayOpen for the folder of a backend on this computer.
func (r *Runtime) mayOpenFolder(root string) error {
	if r.mayOpen == nil {
		return nil
	}
	root, err := filepath.Abs(root) // as the backend does it
	if err != nil {
		return err
	}
	return r.mayOpen(root)
}

// GetToken also understands AccessToken and RefreshToken in old configurations. Let it rewrite only a private copy here.
func isToken(text string) bool {
	token, err := oauthutil.GetToken("", configmap.Simple{"token": text})
	return err == nil && token.AccessToken != ""
}

// largestPart is how much of a file fits into one packet of SFTP. Our library ends the connection when a larger packet than 256 KiB comes, and so
// does OpenSSH. If OpenSSH is asked for more, it sends less, and most of what comes is in vain, see SFTPFile.WriteTo.
const largestPart = 255 * fs.Kibi

// check is checkOptions for a backend that is about to be opened. It returns the values that the
// engine sets itself.
func (r *Runtime) check(ctx context.Context, o *opening, provider string, options fs.Options, m configmap.Mapper) (configmap.Simple, error) {
	values, err := r.checkOptions(provider, options, m)
	if err != nil {
		return nil, err
	}
	if reason := gap(provider, values); reason != "" {
		o.addGap(reason)
	}
	if readsKeys(provider, options, values) {
		o.readKeys()
	}
	// Google Cloud Storage takes the account of this computer if a connection has no sign-in of its own that is of any use. That is only for the
	// servers of Google.
	isGoogle := provider == "google cloud storage"
	isElsewhere := isGoogle && !policy.StaysAtService(provider, values)
	var google configmap.Simple
	signIn := values
	if isElsewhere {
		// Another read can find the file empty or the sign-in gone. In either case rclone could use the account of this computer.
		google = configmap.Simple{
			"service_account_file":        "",
			"service_account_credentials": values["service_account_credentials"],
			"env_auth":                    "false",
			"anonymous":                   cmp.Or(values["anonymous"], "false"),
			"access_token":                values["access_token"],
			"client_credentials":          cmp.Or(values["client_credentials"], "false"),
		}
		signIn = google
	}
	// Some backends would ask for "rclone config" then, or say something else that helps nobody.
	if in, _ := policy.SignInOf(provider); in.Browser && !policy.SignsInOtherwise(signIn) {
		switch token := values[in.Option]; {
		case token == "" && (!isGoogle || isElsewhere):
			return nil, wire.Errorf(wire.CodeRemoteAuthFailed, "nobody has signed in to this connection yet; sign in")
		case token != "" && (!json.Valid([]byte(token)) || isElsewhere && !isToken(token)):
			return nil, wire.Errorf(wire.CodeRemoteAuthFailed, "the saved sign-in of this connection is damaged; sign in again")
		case isElsewhere:
			google["token"] = token
		}
	}
	if isElsewhere {
		return google, nil
	}

	switch provider {
	case "sftp":
		managed, err := r.checkSSH(ctx, o, m)
		if part := fs.SizeSuffix(0); err == nil && part.Set(values["chunk_size"]) == nil && part > largestPart {
			managed["chunk_size"] = largestPart.String()
		}
		return managed, err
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
		// Otherwise names that cannot be decrypted are left out without an error, damaged blocks come as zeros, and plain names are in the log.
		return configmap.Simple{"strict_names": "true", "pass_bad_blocks": "false", "show_mapping": "false"}, nil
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

// readsKeys reports whether a backend reads something for its sign-in that can be another one the next time: a file, the keys of the
// SSH agent, or what a program of the service has left on this computer, such as the sign-in of gcloud.
func readsKeys(provider string, options fs.Options, values map[string]string) bool {
	usesAgent, _ := strconv.ParseBool(values["key_use_agent"])
	if provider == "sftp" && (usesAgent || values["pass"] == "" && values["key_file"] == "" && values["key_pem"] == "") {
		return true
	}
	if on, _ := strconv.ParseBool(values["env_auth"]); on || provider == "google cloud storage" && values["token"] == "" {
		return true
	}
	return slices.ContainsFunc(options, func(option fs.Option) bool {
		return values[option.Name] != "" && policy.Classify(describe(provider, option)) == policy.File
	})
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

// checkSSH makes sure that the user trusts the server, and pins its key. If others lead there, it signs in to them first.
func (r *Runtime) checkSSH(ctx context.Context, o *opening, m configmap.Mapper) (configmap.Simple, error) {
	server, err := newSSHServer(m)
	if err != nil {
		return nil, err
	}
	proxy := server.SocksProxy
	if jump, _ := m.Get(jumpOption); jump != "" {
		if err := r.lead(ctx, o, &server, jump); err != nil {
			return nil, err
		}
		if proxy, err = server.before.Proxy(); err != nil {
			return nil, err
		}
	}
	o.addServer(server)
	key, err := r.keys.trusted(ctx, server)
	if err != nil {
		return nil, err
	}
	return configmap.Simple{
		"socks_proxy":         proxy,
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
		// As in GetToken, a malformed old field must not hide a valid token in the current format from this check.
		if name == "token" {
			var old struct{ AccessToken, RefreshToken string }
			if json.Unmarshal([]byte(value), &old) == nil && (old.AccessToken != "" || old.RefreshToken != "") {
				parts = append(parts, old.AccessToken, old.RefreshToken)
			}
		}
	}
	return parts
}
