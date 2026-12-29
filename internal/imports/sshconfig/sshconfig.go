// Package sshconfig reads the settings of OpenSSH for a user, as ssh itself reads them. It starts no program and asks no
// server, so there are conditions that it cannot decide. It says so then. A test compares it with ssh.
package sshconfig

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

var (
	// ErrInvalid means that the file is no such configuration, or that ssh would refuse it. LineError says more.
	ErrInvalid = errors.New("this is not a configuration of ssh")
	// ErrTooLarge and ErrCircle are kinds of ErrInvalid.
	ErrTooLarge = fmt.Errorf("%w: it is too large", ErrInvalid)
	ErrCircle   = fmt.Errorf("%w: too many files include each other", ErrInvalid)
	// ErrRclone is one too. A file of rclone has lines such as "host = nas", which ssh would take for the start of a block.
	ErrRclone = fmt.Errorf("%w: it looks like one of rclone", ErrInvalid)
)

// LineError is ErrInvalid with the number of the line. It never repeats the line.
type LineError struct{ Line int }

func (e LineError) Error() string { return ErrInvalid.Error() }
func (e LineError) Unwrap() error { return ErrInvalid }

// BadFiles are the files that Include has left out. It is an error that Include can return beside the others.
type BadFiles []BadFile

// BadFile has the reason as a text for people, which can have the path of the file in it, but nothing of its content.
type BadFile struct{ Name, Why string }

func (BadFiles) Error() string { return "some files are left out" }

const (
	// MaxSize is the size of the largest file that Read takes, also of one that another file includes.
	MaxSize = 1 << 20
	// MaxFiles is the number of files that it takes, and of patterns in Include.
	MaxFiles = 200
)

// Each name in a file asks every condition in it, and a file can include others, so a small one can be a lot of work.
const (
	maxConnections = 1000
	maxDepth       = 16          // files in files, as in ssh
	maxBytes       = 8 << 20     // of all files
	maxParts       = 500_000     // lines and values of all files
	maxSteps       = 200_000_000 // characters that are looked at; this takes less than a second
	lineSteps      = 5           // a line or a condition is as much work as so many characters
	maxName        = 255         // bytes of a server's name
	maxPath        = 4096        // bytes of a path
	maxKeys        = 100         // key files of one server, as in ssh
	maxWarnings    = 20
	maxDomains     = 32 // for the full name of a server, as in ssh
	maxNamed       = 3  // files or lines that one note names
)

// Config is what a file can depend on.
type Config struct {
	Home     string // the home folder of the user
	User     string // the name of the user on this computer
	HostName string // of this computer, for %l and %L
	// System is the folder with the settings for all users, which has the file ssh_config, or "" to leave them out.
	System string
	// Include returns the files that fit a pattern, by their names, and these names in their order. The pattern has the whole
	// path. No file is no error, and more than MaxFiles are of no use. If only some of them are left out, the error is
	// BadFiles. If Include is nil, such a line is left out with a warning, and System is not read either.
	Include func(pattern string) (files map[string][]byte, order []string, err error)
	// Exists reports whether a key file is there. If it is nil, all of them are.
	Exists func(path string) bool
}

// Read returns one connection for each name in the file that is no pattern, in their order, and what has to be said about
// the file as a whole.
func Read(data []byte, c Config) (all []found.Connection, warnings []string, err error) {
	r, err := read(data, c)
	if err != nil {
		return nil, nil, err
	}
	names := r.names()
	if len(names) > maxConnections {
		r.warn("The file has %d servers. Only the first %d are here.", len(names), maxConnections)
		names = names[:maxConnections]
	}
	for _, name := range names {
		r.byHop[hop{name: name}], r.taken[name] = name, true
	}
	for _, name := range names {
		r.server(name)
		if r.steps < 0 {
			return nil, nil, ErrTooLarge
		}
	}
	if r.unsaid > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("There are %d more lines like these.", r.unsaid))
	}
	return r.all, r.warnings, nil
}

// server adds the connection for a name, and those for the servers on the way there.
func (r *reader) server(name string) {
	to := hop{name: name}
	chain, word, problem := r.chain(to)
	next := ""
	if problem == "" {
		var ok bool
		if next, ok = r.through(chain[1:]); !ok {
			word, problem = r.resolve(to).way.word, "Too many servers in this file stand only in a way to others."
		}
	}
	c := r.connection(to, name, "sftp", next)
	if problem != "" {
		c.Notes = append(c.Notes, found.Note{Code: found.Jump, Field: word, Message: problem, Blocks: true})
	}
	r.all = append(r.all, c)
}

// connection returns what ssh would use for a server. through is the key of the connection over which it goes there.
func (r *reader) connection(to hop, key, typ, through string) found.Connection {
	h := r.resolve(to)
	c := found.Connection{Key: key, Name: key, Type: typ, Options: map[string]string{}, KnownAs: h.values["hostkeyalias"], Through: through}
	note := func(code, field, format string, args ...any) {
		c.Notes = append(c.Notes, found.Note{Code: code, Field: field, Message: fmt.Sprintf(format, args...)})
	}
	block := func(code, field, message string) {
		c.Notes = append(c.Notes, found.Note{Code: code, Field: field, Message: message, Blocks: true})
	}

	if h.address == "" || len(h.address) > maxName {
		block(found.BadValue, "host", "The address of the server has something in it that only ssh can fill in, or it is too long.")
	} else {
		c.Options["host"] = h.address
	}
	if h.user != "" {
		c.Options["user"] = h.user
	} else if h.values["user"] != "" {
		block(found.BadValue, "user", "The name of the user has something in it that only ssh can fill in, or it is too long.")
	}
	if h.port == "" {
		block(found.BadValue, "port", "The port is not a number between 1 and 65535.")
	} else if h.port != defaultPort {
		c.Options["port"] = h.port
	}

	maps.Copy(c.Options, h.way.options)
	if h.way.asksNC && through != "" {
		note(found.Jump, h.way.word, "ssh starts a program on “%s” that connects to this server. filebridge asks “%s” itself for the connection, which its owner has to allow (AllowTcpForwarding).", through, through)
	}
	if len(h.open) > 0 {
		note(found.NotDecided, "", "ssh may use other settings for this server. The file has conditions that only ssh can decide: %s.", Few(h.open))
	}
	if h.renamed() {
		note(found.NotDecided, "host", "ssh looks for the full name of this server, and can have other settings for that (CanonicalizeHostname). filebridge takes the name that stands here.")
	}

	r.keys(h, &c)

	for _, word := range []string{"Ciphers", "MACs", "KexAlgorithms", "HostKeyAlgorithms", "PubkeyAcceptedAlgorithms"} {
		if h.values[strings.ToLower(word)] != "" {
			note(found.LeftOut, word, "%s is left out: filebridge chooses the methods itself and takes only safe ones. A very old server may not have them.", word)
		}
	}
	switch strings.ToLower(h.values["stricthostkeychecking"]) {
	case "no", "off", "accept-new":
		note(found.LeftOut, "StrictHostKeyChecking", "filebridge asks you about the key of a new server, also if ssh does not.")
	}
	for _, other := range []struct{ word, message string }{
		{"BindAddress", "ssh goes to this server from an address of its own (BindAddress). filebridge takes the one that the system chooses."},
		{"BindInterface", "ssh goes to this server through a certain network (BindInterface). filebridge takes the one that the system chooses."},
		{"RevokedHostKeys", "ssh has a list of server keys that it refuses (RevokedHostKeys). filebridge does not read it."},
		{"KnownHostsCommand", "ssh asks a program for the key of this server (KnownHostsCommand), which filebridge does not start. It asks you."},
	} {
		if set(h.values[strings.ToLower(other.word)]) {
			note(found.LeftOut, other.word, "%s", other.message)
		}
	}
	// Here is what can make ssh refuse a key that stands in a usual list. Only ssh knows the settings of an undecided
	// condition, and the full name for which it looks in the lists.
	c.OwnList = r.otherList(h, "userknownhostsfile", filepath.Join(r.Home, ".ssh", "known_hosts")) ||
		r.System != "" && r.otherList(h, "globalknownhostsfile", filepath.Join(r.System, "ssh_known_hosts")) ||
		set(h.values["knownhostscommand"]) || set(h.values["revokedhostkeys"]) || h.openKeys || h.renamed()
	return c
}

// otherList reports whether a setting names another list of server keys than the usual one, also beside it: that list can
// revoke a key of the usual one, or have a newer one. ssh itself adds a second list, whose name ends with a 2, and whoever
// names only the first one leaves that out.
func (r *reader) otherList(h *host, setting, usual string) bool {
	names := h.values[setting]
	if names == "" {
		return false
	}
	is := func(name, usual string) bool {
		path, ok := r.path(name, h)
		return ok && path == usual
	}
	first, second, both := strings.Cut(names, "\n")
	if !is(first, usual) {
		return true
	}
	if both {
		return !is(second, usual+"2")
	}
	return r.Exists(usual + "2")
}

// keys finds what ssh would use to sign in without a password: all key files that are there, in its order, and all certificates.
func (r *reader) keys(h *host, c *found.Connection) {
	note := func(code, field, format string, args ...any) {
		c.Notes = append(c.Notes, found.Note{Code: code, Field: field, Message: fmt.Sprintf(format, args...)})
	}
	if methods := h.values["preferredauthentications"]; isNo(h.values["pubkeyauthentication"]) ||
		methods != "" && !slices.Contains(strings.Split(methods, ","), "publickey") {
		note(found.NoKey, "key_file", "ssh uses no key for this server, so it needs a password.")
		return
	}
	var paths []string
	var unknown bool
	for _, name := range h.keys {
		if strings.EqualFold(name, "none") {
			continue
		}
		if path, ok := r.path(name, h); ok {
			paths = append(paths, path)
		} else {
			unknown = true
		}
	}
	if len(h.keys) == 0 {
		for _, name := range []string{"id_rsa", "id_ecdsa", "id_ed25519"} { // those of ssh that rclone can read, in its order
			paths = append(paths, filepath.Join(r.Home, ".ssh", name))
		}
	}
	if unknown {
		note(found.LeftOut, "key_file", "The path of a key file has something in it that only ssh can fill in, so it is left out.")
	}
	for _, path := range paths {
		// The other half of the key can be in an agent only.
		if r.exists(path) || r.exists(path+".pub") {
			c.KeyFiles = append(c.KeyFiles, path)
		}
	}
	for _, name := range h.certificates {
		if strings.EqualFold(name, "none") {
			continue
		}
		if path, ok := r.path(name, h); ok {
			c.Certificates = append(c.Certificates, path)
		} else {
			note(found.LeftOut, "pubkey_file", "The path of a certificate has something in it that only ssh can fill in, so it is left out.")
		}
	}
	only := h.values["identitiesonly"]
	c.AsksAgent = (only == "" || isNo(only)) && !strings.EqualFold(h.values["identityagent"], "none")
	if v := h.values["identityagent"]; set(v) && strings.Trim(v, "${}") != "SSH_AUTH_SOCK" {
		note(found.LeftOut, "IdentityAgent", "ssh asks another SSH agent for the keys of this server (IdentityAgent). filebridge can only use the usual one.")
	}
	if len(c.KeyFiles) > 0 {
		return
	}
	if len(h.keys) > 0 && len(paths) > 0 {
		note(found.NoKey, "key_file", "The key file is not there: %s.", Few(paths))
	} else {
		note(found.NoKey, "key_file", "There is no key file for this server.")
	}
	for _, other := range []struct{ word, name string }{
		{"GSSAPIAuthentication", "Kerberos"}, {"PKCS11Provider", "a smart card"}, {"SecurityKeyProvider", "a security key"},
	} {
		if v := h.values[strings.ToLower(other.word)]; set(v) && !isNo(v) {
			note(found.LeftOut, other.word, "ssh can sign in with %s here (%s), which filebridge cannot do.", other.name, other.word)
		}
	}
}

func set(value string) bool { return value != "" && !strings.EqualFold(value, "none") }

func isNo(value string) bool {
	return strings.EqualFold(value, "no") || strings.EqualFold(value, "false")
}

// Few names some of a list, and says how many more there are.
func Few(all []string) string {
	if len(all) <= maxNamed {
		return strings.Join(all, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(all[:maxNamed], ", "), len(all)-maxNamed)
}

// exists asks for each file only once: often, many servers have the same key.
func (r *reader) exists(path string) bool {
	if r.Exists == nil {
		return true
	}
	is, ok := r.there[path]
	if !ok {
		is = r.Exists(path)
		r.there[path] = is
	}
	return is
}

// path returns the whole path of a key file. ok is false if only ssh could tell it. A path with a $ is one of these: rclone
// would put a variable of filebridge in its place, and not one of the shell in which ssh runs.
func (r *reader) path(name string, h *host) (path string, ok bool) {
	name, ok = r.inHome(name)
	if !ok {
		return "", false
	}
	path, ok = r.fill(name, h, "")
	if !ok || strings.Contains(path, "$") {
		return "", false
	}
	if !isAbs(path) {
		path = filepath.Join(r.Home, path)
	}
	return filepath.Clean(path), true
}

// inHome puts the home folder in the place of a ~ at the start. The tokens in the result are those of the name.
func (r *reader) inHome(name string) (string, bool) {
	rest, ok := strings.CutPrefix(name, "~")
	if !ok {
		return name, true
	}
	if rest != "" && rest[0] != '/' {
		return "", false // the home folder of somebody else
	}
	return strings.ReplaceAll(r.Home, "%", "%%") + rest, true
}

func isAbs(path string) bool { return filepath.IsAbs(path) || strings.HasPrefix(path, "/") }

// fill puts the values in the place of the tokens, such as %h. without has those that do not count here. ok is false if there is
// one that is not known, or a variable, or if the result is too long. h is nil for what does not depend on the server.
func (r *reader) fill(text string, h *host, without string) (string, bool) {
	if strings.Contains(text, "${") {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		value, ok := text[i:i+1], true
		if value == "%" {
			if i++; i == len(text) || strings.IndexByte(without, text[i]) >= 0 {
				return "", false
			}
			value, ok = r.token(text[i], h)
		}
		if b.WriteString(value); !ok || b.Len() > maxPath {
			return "", false
		}
	}
	return b.String(), true
}

func (r *reader) token(c byte, h *host) (string, bool) {
	switch c {
	case '%':
		return "%", true
	case 'd':
		return r.Home, true
	case 'u':
		return r.User, r.User != ""
	case 'l':
		return r.HostName, r.HostName != ""
	case 'L':
		short, _, _ := strings.Cut(r.HostName, ".")
		return short, short != ""
	}
	if h == nil {
		return "", false
	}
	switch c {
	case 'h':
		return h.address, h.address != ""
	case 'n':
		return h.name, true
	case 'k':
		return cmp.Or(h.values["hostkeyalias"], h.name), true
	case 'p':
		return h.port, h.port != ""
	case 'r':
		return h.user, h.user != ""
	}
	return "", false
}

const defaultPort = "22"

func port(value string) string {
	if value == "" || value == "ssh" {
		return defaultPort
	}
	n, err := strconv.ParseUint(value, 10, 16)
	if err != nil || n == 0 {
		return ""
	}
	return strconv.FormatUint(n, 10)
}

// names returns every name that a Host or Match line of the user spells out, in the order of the files. The file for all users
// names none of his servers: systemd has a name for this computer there.
func (r *reader) names() []string {
	seen := map[string]bool{}
	var names []string
	add := func(l line, patterns []string) {
		for _, p := range patterns {
			if p == "" || strings.ContainsAny(p, "*?!") || seen[p] {
				continue
			}
			seen[p] = true
			// ssh takes "me@server" and "ssh://server" apart, and "-x" for an option.
			if !isName(p) {
				r.warn("%s has a name with which nobody can call ssh. The name was left out.", l)
				continue
			}
			names = append(names, p)
		}
	}
	var walk func([]line)
	walk = func(lines []line) {
		for _, l := range lines {
			switch l.key {
			case "host":
				add(l, l.args)
			case "match":
				for _, c := range l.when {
					if !c.not && (c.key == "host" || c.key == "originalhost") {
						add(l, c.names)
					}
				}
			}
			for _, lines := range l.include {
				walk(lines)
			}
		}
	}
	walk(r.lines)
	return names
}
