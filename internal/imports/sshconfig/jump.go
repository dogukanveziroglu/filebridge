package sshconfig

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/imports/found"
)

const (
	maxHops   = 10  // servers on the way to one
	maxOnWays = 200 // servers that stand only in a way
)

// hop is a server with what a line of the file says about it. ssh starts itself with that for a server on the way to another
// one, so it comes before what the file has for the name.
type hop struct {
	name       string
	user, port string
	key        string // as with -i
	jump       string // the rest of a ProxyJump, or ""
}

// way is how ssh reaches a server.
type way struct {
	next    *hop              // the server through which it goes, or nil
	options map[string]string // for a proxy
	asksNC  bool              // a program on the next server makes the connection
	problem string            // why nobody but ssh can go there, with a %s for the server
	word    string            // the setting that says all of that
}

// way reads ProxyJump and ProxyCommand. Nothing is started: of all commands, only those few are known with which people reach a
// server through another one, and a single unknown word in them makes a program of it.
func (r *reader) way(h *host) way {
	jump, command := h.values["proxyjump"], h.values["proxycommand"]
	switch {
	case set(jump):
		next, ok := r.jump(jump, h)
		if !ok {
			return way{word: "ProxyJump", problem: "filebridge cannot read how ssh reaches %s (ProxyJump)."}
		}
		return way{word: "ProxyJump", next: &next}
	case set(command):
		w, ok := r.command(command, h)
		if fdpass := h.values["proxyusefdpass"]; !ok || fdpass != "" && !isNo(fdpass) {
			w = way{problem: "ssh reaches %s through a program (ProxyCommand), which filebridge does not start."}
		}
		w.word = "ProxyCommand"
		return w
	}
	return way{}
}

// jump returns the last server of a ProxyJump. ssh fills in the values of the target everywhere, also for the servers before it.
func (r *reader) jump(text string, h *host) (to hop, ok bool) {
	if !isJump(text) {
		return hop{}, false
	}
	before, last := "", text
	if i := strings.LastIndexByte(text, ','); i >= 0 {
		before, last = text[:i], text[i+1:]
	}
	to, ok = readJump(last)
	for _, part := range []*string{&to.name, &to.user, &before} {
		if ok {
			*part, ok = r.fill(*part, h, notInWays)
		}
	}
	to.jump = before
	return to, ok && isName(to.name) && found.Readable(to.user)
}

// notInWays are the tokens that ssh does not know in ProxyJump and ProxyCommand.
const notInWays = "dkluL"

// isJump reports whether ssh takes a value for ProxyJump.
func isJump(text string) bool {
	for _, one := range strings.Split(text, ",") {
		if _, ok := readJump(one); !ok {
			return false
		}
	}
	return true
}

// readJump reads user@host:port, or the same as an address with ssh://, as ssh does.
func readJump(text string) (to hop, ok bool) {
	rest, isAddress := strings.CutPrefix(text, "ssh://")
	at := strings.LastIndexByte(rest, '@')
	if isAddress {
		at = strings.IndexByte(rest, '@')
	}
	if at >= 0 {
		to.user, rest = rest[:at], rest[at+1:]
		if isAddress {
			to.user, _, _ = strings.Cut(to.user, ";")
			var err error
			if to.user, err = url.PathUnescape(to.user); err != nil {
				return hop{}, false
			}
		}
		if to.user == "" {
			return hop{}, false
		}
	}
	if isAddress {
		rest = strings.TrimSuffix(rest, "/")
	}
	if inside, isV6 := strings.CutPrefix(rest, "["); isV6 {
		to.name, rest, ok = strings.Cut(inside, "]")
		if !ok || rest != "" && rest[0] != ':' {
			return hop{}, false
		}
		rest = strings.TrimPrefix(rest, ":")
	} else {
		to.name, rest, _ = strings.Cut(rest, ":")
	}
	if rest != "" {
		if to.port = port(rest); to.port == "" {
			return hop{}, false
		}
	}
	return to, to.name != "" && !strings.Contains(to.name, "/") && !(isAddress && strings.ContainsAny(to.name, "%:"))
}

// command reads a ProxyCommand that is one of these:
//
//	ssh -W %h:%p gate
//	ssh gate nc %h %p
//	nc -X 5 -x proxy:1080 %h %p
func (r *reader) command(text string, h *host) (w way, ok bool) {
	text, ok = r.fill(text, h, notInWays)
	if !ok {
		return way{}, false
	}
	words, ok := shellWords(text)
	if !ok || len(words) == 0 {
		return way{}, false
	}
	if program(words[0]) != "ssh" {
		w.options, ok = h.netcat(words)
		return w, ok
	}
	to, target, rest, ok := sshWords(words[1:])
	if !ok || !isName(to.name) {
		return way{}, false
	}
	if path, ok := r.inHome(to.key); !ok || !r.exists(path) {
		to.key = "" // ssh goes on with its other keys then
	}
	w.next = &to
	if target != "" {
		address, port, err := net.SplitHostPort(target)
		return w, err == nil && len(rest) == 0 && h.is(address, port)
	}
	// The server gives the command to a shell once more, so quotes around several words mean nothing.
	proxy, ok := h.netcat(strings.Fields(strings.Join(rest, " ")))
	w.asksNC = true
	return w, ok && proxy == nil
}

// is reports whether this is the address of the server.
func (h *host) is(address, port string) bool {
	return h.address != "" && strings.EqualFold(address, h.address) && port == h.port
}

// sshWords reads the command line of ssh: the server, the address that stands behind -W, and the command for the server.
func sshWords(words []string) (to hop, target string, command []string, ok bool) {
	for len(words) > 0 {
		word := words[0]
		if !strings.HasPrefix(word, "-") {
			if to.name != "" {
				return to, target, words, true
			}
			other := hop{name: word}
			if strings.HasPrefix(word, "ssh://") {
				if other, ok = readJump(word); !ok {
					return hop{}, "", nil, false
				}
			} else if at := strings.LastIndexByte(word, '@'); at >= 0 {
				other = hop{name: word[at+1:], user: word[:at]}
			}
			to.name, to.user, to.port = other.name, cmp.Or(to.user, other.user), cmp.Or(to.port, other.port)
			words = words[1:]
			continue
		}
		words = words[1:]
		letters := strings.TrimLeft(word[1:], "aACkNnqTvx") // what these change does not matter for the way
		if word == "-" {
			return hop{}, "", nil, false
		} else if letters == "" {
			continue
		}
		letter, value := letters[0], letters[1:]
		if value == "" && len(words) > 0 {
			value, words = words[0], words[1:]
		}
		one := map[byte]*string{'W': &target, 'l': &to.user, 'p': &to.port, 'i': &to.key, 'J': &to.jump}[letter]
		if one == nil || value == "" || *one != "" && letter != 'l' && letter != 'p' {
			return hop{}, "", nil, false
		}
		switch letter {
		case 'p':
			value = port(value)
		case 'i':
			if !isAbs(value) && !strings.HasPrefix(value, "~/") {
				value = "" // it depends on the folder in which somebody calls ssh
			}
		}
		if value == "" {
			return hop{}, "", nil, false
		}
		*one = cmp.Or(*one, value) // of a name and a port, ssh takes the first
	}
	return to, target, nil, to.name != ""
}

// netcat reads the command line of nc, which goes to the server directly or through a proxy. The options are those for the
// proxy. ok is false if it does anything else.
func (h *host) netcat(words []string) (options map[string]string, ok bool) {
	if len(words) == 0 || !slices.Contains([]string{"nc", "netcat", "ncat"}, program(words[0])) {
		return nil, false
	}
	hasProxies := program(words[0]) != "ncat" // which has other letters for them
	kind, proxy := "5", ""
	for words = words[1:]; len(words) > 2; words = words[2:] {
		switch letter, value := words[0], words[1]; {
		case letter == "-w", letter == "-q": // when it ends
		case letter == "-X" && hasProxies:
			kind = strings.ToLower(value)
		case letter == "-x" && hasProxies:
			proxy = value
		default:
			return nil, false
		}
	}
	if len(words) != 2 || !h.is(words[0], words[1]) {
		return nil, false
	}
	if proxy == "" {
		return nil, true
	}
	to, ok := readJump(proxy)
	if !ok || !isName(to.name) || strings.ContainsAny(proxy, "@/") {
		return nil, false
	}
	switch kind {
	case "5":
		return map[string]string{"socks_proxy": net.JoinHostPort(to.name, cmp.Or(to.port, "1080"))}, true
	case "connect":
		return map[string]string{"http_proxy": "http://" + net.JoinHostPort(to.name, cmp.Or(to.port, "3128"))}, true
	}
	return nil, false
}

// program returns the name of a program without its folder.
func program(word string) string {
	return strings.TrimSuffix(word[strings.LastIndexAny(word, `/\`)+1:], ".exe")
}

// shellWords takes a command apart. ok is false if it has a character with which a shell would do something, beside quotes.
func shellWords(text string) (words []string, ok bool) {
	text = strings.TrimSpace(text)
	for _, quiet := range []string{" 2>/dev/null", " 2> /dev/null"} {
		text = strings.TrimSuffix(text, quiet)
	}
	var b strings.Builder
	inWord, quote := false, byte(0)
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, inWord = c, true
		case quote == 0 && (c == ' ' || c == '\t'):
			if inWord {
				words = append(words, b.String())
				b.Reset()
				inWord = false
			}
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', strings.IndexByte("%@:._-/+=[],~", c) >= 0,
			quote != 0 && c == ' ', c == '\\' && isOfWindows(b.String()):
			b.WriteByte(c)
			inWord = true
		default:
			return nil, false
		}
	}
	if inWord {
		words = append(words, b.String())
	}
	return words, quote == 0
}

// isOfWindows reports whether a path begins with the letter of a drive. Only there, a backslash does not change what follows.
func isOfWindows(path string) bool { return len(path) >= 2 && path[1] == ':' }

// isName reports whether ssh can be called with a name of a server.
func isName(name string) bool {
	return name != "" && !strings.ContainsAny(name, "@/ \t") && name[0] != '-' && len(name) <= maxName && found.Readable(name)
}

// chain returns the servers on the way to one, beginning with itself. problem says why there is no such way.
func (r *reader) chain(to hop) (all []hop, word, problem string) {
	for {
		all = append(all, to)
		h := r.resolve(to)
		switch w := h.way; {
		case w.problem != "":
			about := "this server"
			if len(all) > 1 {
				about = "“" + to.name + "”, which is on the way to this server,"
			}
			return all, w.word, fmt.Sprintf(w.problem, about)
		case w.next == nil:
			return all, "", ""
		case slices.Contains(all, *w.next), w.next.name == h.address && cmp.Or(w.next.port, defaultPort) == h.port && cmp.Or(w.next.user, h.user) == h.user:
			return all, w.word, "The way to this server leads in a circle, so ssh does not reach it either."
		case len(all) > maxHops:
			return all, w.word, fmt.Sprintf("There are more than %d servers on the way to this one, which is more than filebridge follows.", maxHops)
		default:
			to = *w.next
		}
	}
}

// through returns the key of the connection to the next server on the way, and makes those that no name in the file stands for.
func (r *reader) through(chain []hop) (key string, ok bool) {
	for _, to := range slices.Backward(chain) {
		if key, ok = r.keyOf(to, key); !ok {
			return "", false
		}
	}
	return key, true
}

func (r *reader) keyOf(to hop, next string) (key string, ok bool) {
	if key, ok := r.byHop[to]; ok {
		return key, true
	}
	for _, other := range append([]hop{{name: to.name}}, r.onWays...) {
		if key, ok := r.byHop[other]; ok && other.name == to.name && r.same(to, other) {
			r.byHop[to] = key
			return key, true
		}
	}
	if len(r.onWays) == maxOnWays {
		return "", false
	}
	name := to.name
	if to.port != "" {
		name = net.JoinHostPort(name, to.port)
	}
	if to.user != "" {
		name = to.user + "@" + name
	}
	if to.jump != "" && next != "" {
		name += " via " + next
	}
	key = name
	for n := 2; r.taken[key]; n++ {
		key = fmt.Sprintf("%s (%d)", name, n)
	}
	r.taken[key], r.byHop[to] = true, key
	r.onWays = append(r.onWays, to)
	r.all = append(r.all, r.connection(to, key, "ssh", next))
	return key, true
}

// same reports whether ssh would do the same for two hops with one name. What they say themselves can differ, and with it what the
// file has for them: a "Match user" goes by the name of the user as it stands there, and can change everything else.
func (r *reader) same(to, other hop) bool {
	h, o := r.resolve(to), r.resolve(other)
	return h.address == o.address && h.user == o.user && h.port == o.port && slices.Equal(h.keys, o.keys) && reflect.DeepEqual(h.way, o.way) &&
		reflect.DeepEqual(r.connection(to, to.name, "ssh", to.name), r.connection(other, to.name, "ssh", to.name))
}
