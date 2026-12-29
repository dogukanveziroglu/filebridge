package sshconfig

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

type reader struct {
	Config
	lines    []line
	system   []line   // for all users
	inSystem bool     // these are read just now
	ignored  []string // the words that the user wants ssh to pass over, as patterns
	warnings []string
	unsaid   int  // warnings beyond maxWarnings
	final    bool // a condition asks for a second pass
	files    int
	patterns int // in Include
	bytes    int
	parts    int
	steps    int // what is left of maxSteps
	there    map[string]bool
	blocks   int  // Host and Match lines
	refused  bool // ssh would refuse a line
	strange  int  // the first such line in the file itself

	hosts  map[hop]*host
	all    []found.Connection
	taken  map[string]bool // the keys of all
	byHop  map[hop]string  // their keys again
	onWays []hop           // the servers in byHop that have no name in the file
}

type line struct {
	file string // "" for the first one
	n    int
	key  string // in lower case
	args []string
	// when are the conditions of a Match line. Without any, it never fits.
	when []condition
	// include are the lines of other files. They count only if the block does in which the Include stands, and a block in one
	// of them ends with the file.
	include [][]line
	next    int // for Host and Match, the index of the next such line
}

type condition struct {
	key      string
	not      bool
	names    []string // as they stand there
	patterns []string // as they are compared
}

// used are the settings that matter for a connection. The others that ssh knows are left out without a word.
var used = words(`bindaddress bindinterface canonicaldomains canonicalizehostname canonicalizemaxdots
	canonicalizepermittedcnames certificatefile ciphers globalknownhostsfile gssapiauthentication hostkeyalgorithms hostkeyalias
	hostname identitiesonly identityagent identityfile kexalgorithms knownhostscommand macs pkcs11provider port
	preferredauthentications proxycommand proxyjump proxyusefdpass pubkeyacceptedalgorithms pubkeyauthentication revokedhostkeys
	securitykeyprovider stricthostkeychecking user userknownhostsfile`)

// lists are those with several values, which nobody sees.
var lists = words(`canonicaldomains canonicalizepermittedcnames globalknownhostsfile userknownhostsfile`)

// known are the others: of OpenSSH, also those that it only passes over by now, and those that Apple and Linux systems add.
// ssh refuses a file with any other word.
var known = words(`addkeystoagent addressfamily afstokenpassing applemultipath batchmode canonicalizefallbacklocal
	casignaturealgorithms challengeresponseauthentication channeltimeout checkhostip cipher clearallforwardings compression
	compressionlevel connectionattempts connecttimeout controlmaster controlpath controlpersist dynamicforward
	enableescapecommandline enablesshkeysign escapechar exitonforwardfailure fallbacktorsh fingerprinthash
	forkafterauthentication forwardagent forwardx11 forwardx11timeout forwardx11trusted gatewayports globalknownhostsfile2
	gssapiclientidentity gssapidelegatecredentials gssapikexalgorithms gssapikeyexchange gssapirenewalforcesrekey
	gssapiserveridentity gssapitrustdns hashknownhosts hostbasedacceptedalgorithms hostbasedauthentication hostbasedkeytypes
	ignoreunknown include ipqos kbdinteractiveauthentication kbdinteractivedevices keepalive kerberosauthentication
	kerberostgtpassing localcommand localforward loglevel logverbose nohostauthenticationforlocalhost
	nohostauthenticationforproxycommand numberofpasswordprompts obscurekeystroketiming passwordauthentication
	permitlocalcommand permitremoteopen protocol protocolkeepalives refuseconnection rekeylimit remotecommand
	remoteforward requesttty requiredrsasize rhostsauthentication rhostsrsaauthentication rsaauthentication sendenv
	serveralivecountmax serveraliveinterval sessiontype setenv setuptimeout skeyauthentication stdinnull streamlocalbindmask
	streamlocalbindunlink syslogfacility tag tcpkeepalive tisauthentication tunnel tunneldevice updatehostkeys
	useblacklistedkeys usekeychain useprivilegedport useroaming userknownhostsfile2 usersh verifyhostkeydns versionaddendum
	visualhostkey warnweakcrypto xauthlocation`)

// oldNames are names of settings that ssh still takes.
var oldNames = map[string]string{
	"dsaauthentication": "pubkeyauthentication", "identityfile2": "identityfile",
	"pubkeyacceptedkeytypes": "pubkeyacceptedalgorithms", "smartcarddevice": "pkcs11provider",
}

// notForAll are settings that do not count if they stand in the file for all users. Many systems choose the methods and offer
// Kerberos there, and a note about that at each server would help nobody.
var notForAll = words(`ciphers gssapiauthentication hostkeyalgorithms kexalgorithms macs pubkeyacceptedalgorithms stricthostkeychecking`)

func words(list string) map[string]bool {
	all := map[string]bool{}
	for _, word := range strings.Fields(list) {
		all[word] = true
	}
	return all
}

func read(data []byte, c Config) (*reader, error) {
	r := &reader{Config: c, steps: maxSteps, there: map[string]bool{}, hosts: map[hop]*host{}, taken: map[string]bool{}, byHop: map[hop]string{}}
	lines, err := r.read(data, "", 0)
	if err != nil {
		return nil, err
	}
	if r.strange > 0 && r.blocks == 0 {
		return nil, LineError{r.strange} // something else, and not a file with a mistake
	}
	r.lines = lines
	r.readSystem()
	return r, nil
}

// readSystem reads the settings for all users. ssh takes them after those of the user, so they count where he says nothing.
func (r *reader) readSystem() {
	if r.System == "" || r.Include == nil {
		return
	}
	name := filepath.Join(r.System, "ssh_config")
	files, order, err := r.Include(name)
	if err == nil && len(order) == 0 {
		return // most systems have such a file, but not all
	}
	if err == nil {
		r.inSystem = true
		r.files, r.patterns, r.bytes = 0, 0, 0 // the limits are for the files of one owner
		r.system, err = r.read(files[order[0]], base(name), 0)
	}
	if err != nil {
		r.warn("The settings for all users of this computer, in %s, cannot be read, so they are missing.", name)
	}
}

func (r *reader) read(data []byte, file string, depth int) ([]line, error) {
	r.files++
	r.bytes += len(data)
	if len(data) > MaxSize || r.files > MaxFiles || r.bytes > maxBytes {
		return nil, ErrTooLarge
	}
	if depth > maxDepth {
		return nil, ErrCircle
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, ErrInvalid
	}
	var lines []line
	n, inBlock := 0, false
	for text := range strings.Lines(strings.TrimPrefix(string(data), "\ufeff")) { // some editors put this mark there
		if n++; r.steps < 0 || r.parts > maxParts {
			return nil, ErrTooLarge
		}
		indented := text[0] == ' ' || text[0] == '\t'
		text = strings.Trim(strings.TrimRight(text, " \t\r\n\f"), " \t\r")
		if text == "" || text[0] == '#' {
			continue
		}
		l := line{file: file, n: n}
		var rest string
		l.key, rest = word(text)
		if name, ok := oldNames[l.key]; ok {
			l.key = name
		}
		block := l.key == "host" || l.key == "match"
		if block {
			r.blocks++
			inBlock = true
		}
		if text[0] == '[' && text[len(text)-1] == ']' && !inBlock {
			return nil, ErrRclone
		}
		if !block && !used[l.key] && !known[l.key] {
			if r.fits(r.ignored, l.key) {
				continue
			}
			if indented {
				r.refuse(l, "begins with a word that ssh does not know")
				continue
			}
			// It can be a Host with a mistake, and what comes after it would count for the servers before it.
			r.mark(l)
			r.warn("%s begins with a word that ssh does not know. It was left out, and so was what follows up to the next Host or Match.", l)
			if last := len(lines) - 1; last < 0 || !lines[last].dead() {
				lines = append(lines, line{file: file, n: n, key: "match"})
			}
			continue
		}
		args, ok := split(rest)
		switch {
		case (!ok || len(args) == 0) && (l.key == "proxyjump" || l.key == "proxycommand"):
			r.mark(l)
			l.args = []string{","} // nobody can read that, so it blocks. Without it, the connection would go another way.
		case !ok:
			r.refuse(l, "has a quote that does not end")
		case len(args) == 0:
			r.refuse(l, "has no value")
		case block || l.key == "include":
			l.args = args
		case l.key == "ignoreunknown":
			r.ignored = append(r.ignored, strings.Split(strings.ToLower(args[0]), ",")...)
			r.parts += strings.Count(args[0], ",") + 1
			continue
		case !used[l.key], r.inSystem && notForAll[l.key]:
			continue
		case l.key == "proxyjump":
			// ssh reads quotes as a part of the name here.
			rest, _, _ = strings.Cut(rest, "#")
			l.args = []string{strings.TrimRight(rest, " \t")}
			if !isJump(l.args[0]) {
				r.mark(l)
			}
		case l.key == "proxycommand":
			l.args = []string{rest} // for a shell, with its quotes
		case l.key == "knownhostscommand":
			l.args = []string{strings.Join(args, " ")} // a whole line, which nobody sees
		case lists[l.key]:
			l.args = []string{strings.Join(args, "\n")}
		case args[0] == "":
			r.refuse(l, "has no value")
		case len(args) > 1:
			r.refuse(l, "has more than one value")
		case len(args[0]) > maxPath:
			r.refuse(l, "has a value that is too long")
		case !found.Readable(args[0]):
			r.refuse(l, "has characters that nobody can read")
		default:
			l.args = args
		}
		switch {
		case l.key == "match" && l.args != nil:
			if l.when, ok = conditions(args); !ok {
				r.refuse(l, "has a condition that ssh does not know")
			}
			for _, c := range l.when {
				r.final = r.final || c.key == "final" && !c.not
				r.parts += len(c.names)
			}
		case l.key == "include" && l.args != nil:
			for _, pattern := range l.args {
				more, err := r.include(l, pattern, depth)
				if err != nil {
					return nil, err
				}
				l.include = append(l.include, more...)
			}
		case l.args == nil && !block:
			continue
		}
		// A block with a mistake stays, as one that never fits. Its settings would count for the block before it otherwise.
		if r.parts += 1 + len(l.args); r.parts > maxParts {
			return nil, ErrTooLarge
		}
		lines = append(lines, l)
	}
	next := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if lines[i].key == "host" || lines[i].key == "match" {
			lines[i].next, next = next, i
		}
	}
	return lines, nil
}

func (r *reader) include(l line, pattern string, depth int) ([][]line, error) {
	if r.Include == nil {
		r.warn("%s includes other files, which are not here. Their settings are missing.", l)
		return nil, nil
	}
	if r.patterns++; r.patterns > MaxFiles {
		return nil, ErrTooLarge
	}
	pattern, ok := r.inHome(pattern)
	if ok {
		pattern, ok = r.fill(pattern, nil, "")
	}
	if !ok {
		r.warn("%s includes a file with a name that only ssh can fill in. Its settings are missing.", l)
		return nil, nil
	}
	if !isAbs(pattern) {
		folder := filepath.Join(r.Home, ".ssh")
		if r.inSystem {
			folder = r.System
		}
		pattern = filepath.Join(folder, pattern)
	}
	files, order, err := r.Include(pattern)
	bad, some := errors.AsType[BadFiles](err)
	if err != nil && !some {
		r.warn("%s includes a file that cannot be read. Its settings are missing.", l)
		return nil, nil
	}
	for _, file := range bad {
		if !found.Readable(file.Why) { // because of its path
			file.Why = "filebridge cannot read it, or others can change it"
		}
		r.warn("%s includes %s, whose settings are missing: %s", l, base(file.Name), file.Why)
	}
	var all [][]line
	for _, name := range order {
		lines, err := r.read(files[name], base(name), depth+1)
		if errors.Is(err, ErrTooLarge) || errors.Is(err, ErrCircle) {
			return nil, err
		}
		if err != nil {
			r.warn("%s includes %s, which is not a configuration of ssh. Its settings are missing.", l, base(name))
			continue
		}
		all = append(all, lines)
	}
	return all, nil
}

// base is the name of a file for people.
func base(path string) string {
	if name := filepath.Base(path); found.Readable(name) {
		return name
	}
	return "a file with a name that nobody can read"
}

// dead reports whether this is a Match line that never fits, so that what follows counts for nobody.
func (l line) dead() bool { return l.key == "match" && l.when == nil }

func (l line) String() string {
	if l.file == "" {
		return fmt.Sprintf("Line %d", l.n)
	}
	return fmt.Sprintf("Line %d of %s", l.n, l.file)
}

func (r *reader) refuse(l line, what string) {
	r.mark(l)
	r.warn("%s %s, so it was left out.", l, what)
}

// mark remembers that ssh would refuse a line.
func (r *reader) mark(l line) {
	r.refused = true
	if r.strange == 0 && l.file == "" {
		r.strange = l.n
	}
}

func (r *reader) warn(format string, args ...any) {
	if len(r.warnings) >= maxWarnings {
		r.unsaid++
		return
	}
	r.warnings = append(r.warnings, fmt.Sprintf(format, args...))
}

// word returns the first word of a line in lower case, and the rest. One = can stand between them, but not after a word in
// quotes.
func word(text string) (key, rest string) {
	if text[0] == '"' {
		key, rest, _ = strings.Cut(text[1:], `"`)
		return strings.ToLower(key), strings.TrimLeft(rest, " \t")
	}
	if end := strings.IndexAny(text, " \t=\""); end >= 0 {
		key, rest = text[:end], text[end:]
	} else {
		key = text
	}
	rest = strings.TrimLeft(rest, " \t")
	return strings.ToLower(key), strings.TrimLeft(strings.TrimPrefix(rest, "="), " \t")
}

// split takes the values of a line apart as argv_split of OpenSSH does it. A # begins a comment. ok is false if a quote does
// not end.
func split(s string) (args []string, ok bool) {
	var b strings.Builder
	inWord, quote := false, byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && (strings.IndexByte(`'"\`, s[i+1]) >= 0 || quote == 0 && s[i+1] == ' '):
			i++
			b.WriteByte(s[i])
			inWord = true
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, inWord = c, true
		case quote == 0 && (c == ' ' || c == '\t'):
			if inWord {
				args = append(args, b.String())
				b.Reset()
				inWord = false
			}
		case quote == 0 && c == '#' && !inWord:
			return args, true
		default:
			b.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		args = append(args, b.String())
	}
	return args, quote == 0
}

// conditions takes a Match line apart. ok is false if ssh would refuse it.
func conditions(args []string) (all []condition, ok bool) {
	for i := 0; i < len(args); i++ {
		word, not := strings.CutPrefix(args[i], "!")
		key, value, joined := strings.Cut(word, "=")
		c := condition{key: strings.ToLower(key), not: not}
		switch c.key {
		case "all": // alone or last
			if i != len(args)-1 {
				return nil, false
			}
			all = append(all, c)
			continue
		case "canonical", "final":
			all = append(all, c)
			continue
		case "host", "originalhost", "user", "localuser", "exec", "localnetwork", "tagged", "command", "version", "sessiontype":
		default:
			return nil, false
		}
		if !joined {
			if i++; i == len(args) {
				return nil, false
			}
			value = args[i]
		}
		if value == "" && c.key != "tagged" && c.key != "command" {
			return nil, false
		}
		c.names = strings.Split(value, ",")
		c.patterns = c.names
		if c.key == "host" || c.key == "originalhost" {
			c.patterns = strings.Split(strings.ToLower(value), ",")
		}
		all = append(all, c)
	}
	return all, len(all) > 0
}
