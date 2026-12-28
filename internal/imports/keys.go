package imports

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
	"github.com/dogukanveziroglu/filebridge/internal/imports/sshconfig"
	"github.com/dogukanveziroglu/filebridge/internal/store"
	"github.com/dogukanveziroglu/filebridge/internal/wire"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// keyFile is what the preview says about a file with a key. It never has anything of the content.
type keyFile int

const (
	keyMissing keyFile = iota
	keyUsable
	keyLocked // it needs a passphrase
	keyPublic // only the public half, so the SSH agent has the other one
	keyUnreadable
	keySilent // its disk does not answer
)

// lookAtKey reads a file with a private key.
func lookAtKey(path string) keyFile {
	data, _, err := readUsual(path)
	if errors.Is(err, fs.ErrNotExist) {
		return keyMissing
	} else if errors.Is(err, errSilent) {
		return keySilent
	} else if err != nil {
		return keyUnreadable
	}
	return whatKey(data)
}

func whatKey(data []byte) keyFile {
	_, err := ssh.ParsePrivateKey(data)
	if err == nil {
		return keyUsable
	}
	if locked, ok := errors.AsType[*ssh.PassphraseMissingError](err); ok {
		if locked.PublicKey != nil && (strings.HasPrefix(locked.PublicKey.Type(), "sk-") || locked.PublicKey.Type() == ssh.InsecureKeyAlgoDSA) {
			return keyUnreadable // with its passphrase too: it is on a security key, or of a kind that nobody takes any more
		}
		return keyLocked
	}
	if _, _, _, _, err := ssh.ParseAuthorizedKey(data); err == nil {
		return keyPublic
	}
	return keyUnreadable
}

// publicHalf returns the public half of a key file, which can also stand beside it, or nil if nobody can tell it without the
// passphrase.
func publicHalf(path string) ssh.PublicKey {
	if data, _, err := readUsual(path); err == nil {
		if half := halfIn(data); half != nil {
			return half
		}
	}
	data, _, err := readUsual(path + ".pub")
	if err != nil {
		return nil
	}
	key, _, _, _, _ := ssh.ParseAuthorizedKey(data)
	return key
}

// halfIn returns the public half that stands in the content of a key file.
func halfIn(data []byte) ssh.PublicKey {
	signer, err := ssh.ParsePrivateKey(data)
	if err == nil {
		return signer.PublicKey()
	}
	if locked, ok := errors.AsType[*ssh.PassphraseMissingError](err); ok && locked.PublicKey != nil {
		return locked.PublicKey
	}
	key, _, _, _, _ := ssh.ParseAuthorizedKey(data)
	return key
}

// keyring is what a preview knows about the keys of the user beside b.keyFiles.
type keyring struct {
	halves    map[string]ssh.PublicKey // of the key files, by their paths
	agentKeys []ssh.PublicKey
	asked     bool // the agent was asked for them
}

func (b *builder) lookAt(path string) keyFile {
	at := b.computer.expand(path)
	what, seen := b.keyFiles[at]
	if !seen {
		what = lookAtKey(at)
		b.keyFiles[at] = what
	}
	return what
}

func (b *builder) half(path string) ssh.PublicKey {
	at := b.computer.expand(path)
	half, seen := b.halves[at]
	if !seen {
		half = publicHalf(at)
		if b.halves == nil {
			b.halves = map[string]ssh.PublicKey{}
		}
		b.halves[at] = half
	}
	return half
}

// keysOfAgent returns the public halves of the keys that the SSH agent has.
func (b *builder) keysOfAgent() []ssh.PublicKey {
	if b.agent && !b.asked {
		b.asked = true
		b.agentKeys, _ = b.computer.askAgent()
	}
	return b.agentKeys
}

func (b *builder) agentHas(key ssh.PublicKey) bool {
	return key != nil && slices.ContainsFunc(b.keysOfAgent(), func(other ssh.PublicKey) bool { return sameKey(key, other) })
}

func sameKey(one, other ssh.PublicKey) bool { return bytes.Equal(one.Marshal(), other.Marshal()) }

// checkSSH finds out whether the key of a connection can be used. rclone would only say it later, and
// not in a way that tells people what to do.
func (b *builder) checkSSH(e *entry, c found.Connection) {
	if e.blocked() {
		return // nobody needs the key, so its file is not even looked at
	}
	if path := e.options["pubkey_file"]; path != "" && !isFile(b.computer.expand(path)) {
		delete(e.options, "pubkey_file")
		e.view.Notes = slices.DeleteFunc(e.view.Notes, func(n wire.ImportNote) bool { return n.Field == "pubkey_file" })
		e.note(found.LeftOut, "pubkey_file", "The certificate %s is left out: there is no such file on this computer.", path)
	}
	b.chooseKey(e, c)
	path, pem := e.options["key_file"], e.options["key_pem"]
	fromAgent := isOn(e.options["key_use_agent"])
	switch {
	case pem != "":
		switch whatKey(connection.PEM(pem)) {
		case keyLocked:
			if e.lacks("key_file_pass") {
				e.need(missing, "key_file_pass", "The key has a passphrase.")
				b.tellWhatStandsIn(e, halfIn(connection.PEM(pem)), "this key")
			}
		case keyPublic, keyUnreadable:
			e.block(badKey, "key_pem", "The key in key_pem cannot be read.")
		}
	case path == "" && fromAgent, path == "" && b.source == wire.ImportRclone && e.lacks("pass"):
		// Without a password and a key, rclone takes one from the agent.
		if b.agent {
			more := ""
			if len(b.keysOfAgent()) == 0 {
				more = " At the moment it has none."
			}
			e.note(usesAgent, "key_use_agent", "The SSH agent has to have a key for this server.%s", more)
			return
		}
		delete(e.options, "key_use_agent")
		if e.lacks("pass") {
			e.need(missing, "pass", "The other program takes a key from the SSH agent, which filebridge cannot find. Enter a password, or start filebridge where the agent is.")
		}
	case path == "" && e.lacks("pass"):
		if b.agent {
			e.need(missing, "pass", "Enter a password, or use the SSH agent.")
		} else {
			e.need(missing, "pass", "Enter a password.")
		}
	case path != "":
		b.checkKeyFile(e, path, fromAgent)
	}
}

// chooseKey takes one of the keys that ssh would try one after the other, because a connection of rclone has only one: the
// first that can be used as it is, or else the first that lacks its passphrase, and of these one that the SSH agent has.
func (b *builder) chooseKey(e *entry, c found.Connection) {
	e.keyFiles, e.asksAgent = c.KeyFiles, c.AsksAgent
	var ready, lockedInAgent, locked, onlyInAgent, unreadable []string
	for _, path := range c.KeyFiles {
		switch b.lookAt(path) {
		case keyUsable:
			ready = append(ready, path)
		case keyLocked:
			if b.agentHas(b.half(path)) { // ssh tries these first, and an old key can lie before the one in use
				lockedInAgent = append(lockedInAgent, path)
			} else {
				locked = append(locked, path)
			}
		case keyUnreadable, keySilent:
			unreadable = append(unreadable, path)
		default: // only the public half is here
			if b.agentHas(b.half(path)) {
				ready = append(ready, path)
			} else {
				onlyInAgent = append(onlyInAgent, path)
			}
		}
	}
	if usable := slices.Concat(ready, lockedInAgent, locked); len(usable) > 0 {
		path := usable[0]
		e.options["key_file"] = path
		if what := b.lookAt(path); what != keyUsable && what != keyLocked {
			e.options["key_use_agent"] = "true"
		}
		if len(usable) > 1 {
			e.note(found.OneKey, "key_file", "ssh would also try %s. A connection has only one key file.", sshconfig.Few(usable[1:]))
		}
		b.chooseCertificate(e, c.Certificates)
		b.tellAboutAgent(e, c)
	} else if len(c.Certificates) > 0 {
		e.note(found.LeftOut, "pubkey_file", "The certificate %s is left out: it only counts together with its key file, and filebridge has found none that it can use.", sshconfig.Few(c.Certificates))
	}
	if len(unreadable) > 0 {
		e.note(badKey, "key_file", "filebridge cannot use %s: the file cannot be read, or it is a kind of key that only ssh knows.", sshconfig.Few(unreadable))
	}
	if len(onlyInAgent) > 0 {
		e.note(usesAgent, "key_file", "filebridge cannot use %s: the key has to be in an SSH agent, and filebridge finds none that has it.", sshconfig.Few(onlyInAgent))
	}
}

// tellAboutAgent says if ssh would go on with keys that the connection does not have.
func (b *builder) tellAboutAgent(e *entry, c found.Connection) {
	path := e.options["key_file"]
	mine := b.half(path)
	if b.lookAt(path) == keyLocked && !b.agentHas(mine) {
		return // tellWhatStandsIn says what the agent is good for
	}
	if c.AsksAgent && slices.ContainsFunc(b.keysOfAgent(), func(other ssh.PublicKey) bool { return mine == nil || !sameKey(mine, other) }) {
		e.note(usesAgent, "key_file", "ssh would also try the keys of the SSH agent. This connection uses only the key %s.", path)
	}
}

// chooseCertificate takes the certificate that belongs to the key, as ssh does: one that the file names, or the one beside it.
// If a server refuses it, the engine goes on with the key alone, also as ssh does. But with a certificate of another key, rclone
// does not even ask the server.
func (b *builder) chooseCertificate(e *entry, named []string) {
	path := e.options["key_file"]
	beside := path + "-cert.pub"
	all := slices.Clone(named)
	if !slices.Contains(named, beside) {
		all = append(all, beside)
	}
	leftOut := func(path, why string) {
		e.note(found.LeftOut, "pubkey_file", "The certificate %s is left out: %s.", path, why)
	}
	half, now := b.half(path), uint64(time.Now().Unix())
	for _, at := range all {
		certificate, err := readCertificate(b.computer.expand(at))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if at != beside {
				leftOut(at, "there is no such file on this computer")
			}
		case err != nil || certificate.CertType != ssh.UserCert:
			leftOut(at, "it cannot be read, or it is not one for users")
		case half != nil && !sameKey(certificate.Key, half):
			leftOut(at, "it is for another key than "+path)
		case isOn(e.options["key_use_agent"]):
			leftOut(at, "it only counts if the key is not in the SSH agent")
		case now < certificate.ValidAfter || now >= certificate.ValidBefore:
			leftOut(at, "it is not valid at the moment. If the server needs it, renew it and import this server again")
		case e.options["pubkey_file"] == "":
			e.options["pubkey_file"] = at
			if half == nil {
				e.note(found.NotDecided, "pubkey_file", "Only the passphrase shows whether the certificate %s belongs to the key %s. If it does not, filebridge leaves it out.", at, path)
			}
		case half == nil:
			leftOut(at, "nobody can tell without the passphrase whether it belongs to the key "+path+
				". If it does, write the public half of the key to "+path+".pub and import this server again")
		}
	}
}

// tellWhatStandsIn says if the SSH agent cannot stand in for the passphrase of a locked key, or only with other keys. The user
// has to know that before the choice between the two. what names the key.
func (b *builder) tellWhatStandsIn(e *entry, half ssh.PublicKey, what string) {
	switch {
	case !b.agent:
	case e.options["pubkey_file"] != "":
		e.note(usesAgent, "pubkey_file", "The SSH agent cannot stand in for the passphrase of this key, because the certificate would not count.")
	case b.agentHas(half):
	case len(b.keysOfAgent()) == 0:
		e.note(usesAgent, "key_file_pass", "The SSH agent has no key at the moment, so it cannot stand in for the passphrase. ssh-add gives it one.")
	case half == nil:
		e.note(usesAgent, "key_file_pass", "Nobody can tell without the passphrase whether the SSH agent has %s. With the agent, the connection tries every key that it has.", what)
	case e.asksAgent:
		e.note(usesAgent, "key_file_pass", "The SSH agent does not have %s. With the agent, the connection tries every key that it has, as ssh does.", what)
	default:
		e.note(usesAgent, "key_file_pass", "The SSH agent does not have %s, so it cannot stand in for the passphrase. ssh-add gives it the key.", what)
	}
}

// useAgent changes the options of a connection so that it takes its key from the SSH agent. It fails if that cannot work: with a
// key that the agent does not have, rclone tries none of the others.
func (t *taking) useAgent(e *entry, options map[string]string) error {
	refused := func(format string, args ...any) error {
		return wire.Errorf(wire.CodeOptionInvalid, format, args...).WithField("use_agent")
	}
	keys, there := t.askAgent()
	path := options["key_file"]
	half := t.computer.halfOf(options)
	has := half != nil && slices.ContainsFunc(keys, func(other ssh.PublicKey) bool { return sameKey(half, other) })
	switch {
	case !there:
		return refused("filebridge cannot find the SSH agent")
	case options["pubkey_file"] != "":
		// With the agent, rclone does not show it to the server.
		return refused("the key has a certificate, which only counts with the passphrase of the key")
	case len(keys) == 0:
		return refused("the SSH agent has no key at the moment; ssh-add gives it one")
	case half != nil && !has && !e.asksAgent:
		return refused("the SSH agent does not have the key of this entry; enter the passphrase, or give the key to the agent with ssh-add")
	}
	options["key_use_agent"] = "true"
	delete(options, "key_pem") // rclone would try to open it all the same
	if path != "" {
		// rclone needs the public half to find the other one, and takes the one beside the file.
		beside := publicHalf(t.computer.expand(path) + ".pub")
		if !has || beside == nil || !sameKey(beside, half) {
			delete(options, "key_file")
		}
	}
	return nil
}

// halfOf returns the public half of the key that a connection names, or nil if it names none or nobody can tell.
func (c computer) halfOf(options map[string]string) ssh.PublicKey {
	if pem := options["key_pem"]; pem != "" {
		return halfIn(connection.PEM(pem))
	}
	if path := options["key_file"]; path != "" {
		return publicHalf(c.expand(path))
	}
	return nil
}

func readCertificate(path string) (*ssh.Certificate, error) {
	data, _, err := readUsual(path)
	if err != nil {
		return nil, err
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(data)
	if err != nil {
		return nil, err
	}
	certificate, ok := key.(*ssh.Certificate)
	if !ok {
		return nil, errors.New("this is no certificate")
	}
	return certificate, nil
}

func (b *builder) checkKeyFile(e *entry, path string, fromAgent bool) {
	what := b.lookAt(path)
	switch {
	case fromAgent, what == keyPublic:
		if !b.agent {
			e.block(usesAgent, "key_file", "The key %s is in the SSH agent, which filebridge cannot find. Start filebridge where the agent is.", path)
			return
		}
		if what != keyPublic && b.lookAt(path+".pub") != keyPublic {
			delete(e.options, "key_file") // rclone needs the public half to find the other one
		}
		e.options["key_use_agent"] = "true"
		more := ""
		if !b.agentHas(b.half(path)) {
			more = " At the moment it does not."
		}
		e.note(usesAgent, "key_use_agent", "The SSH agent has to have the key %s.%s", path, more)
	case what == keyMissing:
		e.block(badKey, "key_file", "The key %s is not on this computer.", path)
	case what == keyUnreadable:
		e.block(badKey, "key_file", "The key %s cannot be read.", path)
	case what == keySilent:
		e.block(badKey, "key_file", "The key %s cannot be read: %v.", path, errSilent)
	case what == keyLocked && e.lacks("key_file_pass"):
		e.need(missing, "key_file_pass", "The key %s has a passphrase.", path)
		b.tellWhatStandsIn(e, b.half(path), "the key "+path)
	}
}

// expand returns the path as rclone uses it, with the variables of this process.
func (c computer) expand(path string) string { return connection.ExpandPath(path, c.home, c.getenv) }

// agentTime is how long an SSH agent may take for an answer. Nobody is asked for it.
const agentTime = 10 * time.Second

// askAgent returns the public halves of the keys in the SSH agent of the user, and whether one answers where rclone looks for
// it. A service that the system has started often has no address of one, or the address of one that has ended.
func (c computer) askAgent() (keys []ssh.PublicKey, there bool) {
	var conn interface {
		io.ReadWriteCloser
		SetDeadline(time.Time) error
	}
	var err error
	if address := c.getenv("SSH_AUTH_SOCK"); runtime.GOOS == "windows" {
		conn, err = os.OpenFile(`\\.\pipe\openssh-ssh-agent`, os.O_RDWR, 0)
	} else if address != "" {
		conn, err = net.DialTimeout("unix", address, agentTime)
	} else {
		return nil, false
	}
	if err != nil {
		return nil, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(agentTime)) // a pipe of Windows can do without
	all, err := agent.NewClient(conn).List()
	if err != nil {
		return nil, false
	}
	for _, one := range all {
		key, err := ssh.ParsePublicKey(one.Blob)
		if _, isCertificate := key.(*ssh.Certificate); err == nil && !isCertificate {
			keys = append(keys, key)
		}
	}
	return keys, true
}

// hasAgent reports whether filebridge can use the SSH agent of the user.
func (c computer) hasAgent() bool {
	_, there := c.askAgent()
	return there
}

// servers are the server keys that the user has approved for ssh.
type servers struct {
	check   ssh.HostKeyCallback // nil if there are none
	lines   map[string][][]byte // of each file
	revoked map[string]bool     // keys, in the form of Marshal
	asked   map[string]ssh.PublicKey
	cost    int // of a question about a server
	left    int // for all questions of a preview
}

// Every name has to be compared with every line, and ssh can write the names in a form that takes long on purpose. Many
// servers and a long list would keep the user waiting for minutes, so there is a limit of a few seconds.
var maxQuestions = 64_000_000 // lines of all questions; a test takes fewer

// hashedCost is how many other lines are as much work as one with a hashed name.
const hashedCost = 16

// maxKnown is larger than maxFile, because some companies hand out the keys of all their servers.
const maxKnown = 16 << 20

// knownServers reads the two usual lists of ssh, and never one that a configuration names.
func (c computer) knownServers(warnings []string) (*servers, []string) {
	s := &servers{lines: map[string][][]byte{}, revoked: map[string]bool{}, asked: map[string]ssh.PublicKey{}, left: maxQuestions}
	places := []string{filepath.Join(c.home, ".ssh", "known_hosts")}
	if c.systemSSH != "" {
		places = append(places, filepath.Join(c.systemSSH, "ssh_known_hosts"))
	}
	var files []string
	for _, path := range places {
		data, info, err := readAtMost(path, maxKnown)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		why := ""
		if err == nil {
			if err := distrust(path, info); err != nil {
				why, _ = asError(err)
				why = " The reason: " + why
			}
			_, err = knownhosts.New(path)
		}
		if err != nil || why != "" {
			warnings = append(warnings, "The list of known servers in "+path+" cannot be used, so filebridge will ask you about the keys of these servers."+why)
			continue
		}
		files, s.lines[path] = append(files, path), bytes.Split(data, []byte("\n"))
		for _, line := range s.lines[path] {
			line = bytes.TrimSpace(line)
			s.cost++
			if bytes.HasPrefix(line, []byte("|")) {
				s.cost += hashedCost - 1
			} else if bytes.HasPrefix(line, []byte("@revoked")) {
				if _, _, key, _, _, err := ssh.ParseKnownHosts(line); err == nil {
					s.revoked[string(key.Marshal())] = true
				}
			}
		}
	}
	if len(files) > 0 {
		s.check, _ = knownhosts.New(files...)
	}
	return s, warnings
}

// hasOwnList reports whether rclone looks for the keys of servers in the file of the option known_hosts_file, and not in the usual
// list of ssh. With "none", it takes every key.
func (c computer) hasOwnList(file string) bool {
	return file != "" && file != "none" && filepath.Clean(c.expand(file)) != filepath.Join(c.home, ".ssh", "known_hosts")
}

// probeKey belongs to nobody. Asked about it, the library answers with all keys that it knows.
var probeKey, _ = ssh.ParsePublicKey([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20" + strings.Repeat("\x01", 32)))

// key returns the key of a server, or nil if ssh does not know one, or more than one of the same type:
// a wrong one would look like an attack later. The types are in the order of the probe of the engine.
func (s *servers) key(host, port string) ssh.PublicKey {
	if s == nil || s.check == nil {
		return nil
	}
	address := net.JoinHostPort(host, port)
	key, ok := s.asked[address] // many entries can lead to one server
	if !ok {
		if s.left -= s.cost; s.left < 0 {
			return nil
		}
		key = s.find(address)
		s.asked[address] = key
	}
	return key
}

// addWarning says it if there were too many questions. Without a server for SSH, s is nil.
func (s *servers) addWarning(warnings []string) []string {
	if s == nil || s.left >= 0 {
		return warnings
	}
	return append(warnings, "The list of known servers is very long, so filebridge has not looked for the keys of all servers. It will ask you about the others.")
}

func (s *servers) find(address string) ssh.PublicKey {
	wrong, ok := errors.AsType[*knownhosts.KeyError](s.check(address, &net.TCPAddr{}, probeKey))
	if !ok {
		return nil
	}
	for _, typ := range []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA} {
		var one ssh.PublicKey
		for _, known := range wrong.Want {
			if known.Key.Type() != typ || s.isAuthority(known) || s.revoked[string(known.Key.Marshal())] {
				continue
			}
			if one != nil && !bytes.Equal(one.Marshal(), known.Key.Marshal()) {
				return nil
			}
			one = known.Key
		}
		if one != nil {
			return one
		}
	}
	return nil
}

// isAuthority reports whether the key only signs the keys of servers. The library does not tell
// these lines from the others.
func (s *servers) isAuthority(known knownhosts.KnownKey) bool {
	lines := s.lines[known.Filename]
	return known.Line < 1 || known.Line > len(lines) || bytes.HasPrefix(bytes.TrimSpace(lines[known.Line-1]), []byte("@"))
}

// parseKey reads a key in the form "type base64".
func parseKey(text string) ssh.PublicKey {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil {
		return nil
	}
	if _, isCertificate := key.(*ssh.Certificate); isCertificate {
		return nil
	}
	return key
}

// trusted is the key as the store has it.
func trusted(address string, key ssh.PublicKey) store.TrustedKey {
	fields := strings.Fields(string(ssh.MarshalAuthorizedKey(key)))
	return store.TrustedKey{Address: address, Type: fields[0], Key: fields[1]}
}
