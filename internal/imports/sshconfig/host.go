package sshconfig

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// host is what ssh would use for one name.
type host struct {
	name         string
	lower        string            // the name in lower case
	address      string            // "" if only ssh could tell it
	user         string            // the same
	port         string            // "" if it is none
	values       map[string]string // of each setting, the first one that fits
	keys         []string          // all of them count, as they stand there
	certificates []string
	open         []string // the conditions that only ssh could decide, and that would change something
	openKeys     bool     // one of them would change which key of the server ssh accepts
	second       bool     // this is the second pass
	full         []string // in the second pass, what ssh can have found as the full name, beside the address
	anyName      bool     // it can also have found any other name
	way          way
}

// block says whether the lines after a Host or Match line count.
type block struct {
	answer answer
	open   string // for "maybe", the condition
}

type answer int

const (
	no answer = iota
	maybe
	yes
)

// resolve returns the same host for the same question: many servers can stand behind one.
func (r *reader) resolve(to hop) *host {
	if h := r.hosts[to]; h != nil {
		return h
	}
	h := &host{name: to.name, lower: strings.ToLower(to.name), values: map[string]string{}}
	r.hosts[to] = h
	for key, value := range map[string]string{"user": strings.ReplaceAll(to.user, "%", "%%"), "port": to.port, "proxyjump": to.jump} {
		if value != "" {
			h.values[key] = value
		}
	}
	if to.key != "" {
		h.keys = []string{to.key}
	}
	h.address = r.address(h)
	all := func() {
		r.apply(h, r.lines, block{answer: yes})
		r.apply(h, r.system, block{answer: yes})
	}
	all()
	canonical := h.values["canonicalizehostname"]
	looks := set(canonical) && !isNo(canonical)
	if r.final || looks {
		// ssh reads everything once more, with the address in the place of the name, also for Host. What it has already stays.
		h.values["hostname"] = strings.ReplaceAll(h.address, "%", "%%")
		h.second = true
		// Behind another server or a program, ssh looks for the full name only if somebody wants that in any case.
		if isDirect := !set(h.values["proxyjump"]) && !set(h.values["proxycommand"]); looks && (isDirect || strings.EqualFold(canonical, "always")) {
			h.findNames()
		}
		all()
	}
	h.port = port(h.values["port"])
	h.user, _ = r.fill(cmp.Or(h.values["user"], strings.ReplaceAll(r.User, "%", "%%")), h, "r")
	h.way = r.way(h)
	return h
}

// findNames finds the names that the server can have in the second pass. ssh asks the network for the full name: it puts each
// domain after a short name, and follows an alias if it may. An address stays as it is.
func (h *host) findNames() {
	if _, err := netip.ParseAddr(h.address); err == nil || h.address == "" {
		return
	}
	h.anyName = set(h.values["canonicalizepermittedcnames"])
	dots, err := strconv.Atoi(h.values["canonicalizemaxdots"])
	if err != nil {
		dots = 1
	}
	if domains := h.values["canonicaldomains"]; set(domains) && strings.Count(h.address, ".") <= dots {
		for domain := range strings.SplitSeq(strings.ToLower(domains), "\n") {
			if len(h.full) == maxDomains {
				break
			}
			h.full = append(h.full, h.address+"."+domain)
		}
	}
}

// renamed reports whether ssh can have another name for the server than filebridge.
func (h *host) renamed() bool { return h.anyName || len(h.full) > 0 }

// address returns the address of the server, or "" if only ssh can tell it.
func (r *reader) address(h *host) string {
	address := h.name
	if pattern, ok := h.values["hostname"]; ok {
		var b strings.Builder
		for i := 0; i < len(pattern); i++ {
			switch {
			case pattern[i] != '%':
				b.WriteByte(pattern[i])
			case strings.HasPrefix(pattern[i+1:], "%"):
				b.WriteByte('%')
				i++
			case strings.HasPrefix(pattern[i+1:], "h"):
				b.WriteString(h.name)
				i++
			default:
				return ""
			}
			if b.Len() > maxPath {
				return ""
			}
		}
		address = b.String()
	}
	if strings.Contains(address, ":") {
		return address // ssh changes only names, and not addresses
	}
	return strings.ToLower(address)
}

func (r *reader) apply(h *host, lines []line, outer block) {
	now, name := outer, h.name
	if h.second {
		name = h.address
	}
	for i := 0; i < len(lines); {
		if r.steps -= lineSteps; r.steps < 0 {
			return
		}
		l := &lines[i]
		i++
		switch l.key {
		case "host":
			switch r.named(h, l.args, name) {
			case no:
				now, i = block{}, l.next
			case maybe:
				now = r.undecided(l, "Host")
			case yes:
				now = outer
			}
		case "match":
			switch now = r.match(h, l); {
			case now.answer == no:
				i = l.next
			case now.answer > outer.answer:
				now = outer
			}
		case "include":
			for _, lines := range l.include {
				r.apply(h, lines, now)
			}
		default:
			r.steps -= len(l.args[0])
			if now.answer == maybe {
				h.note(l, now.open)
			} else if h.set(l) && l.key == "hostname" {
				h.address = r.address(h)
			}
		}
	}
}

// set takes a setting over, if there is none yet. It returns whether it did.
func (h *host) set(l *line) bool {
	if h.has(l) {
		return false
	}
	switch value := l.args[0]; l.key {
	case "identityfile":
		h.keys = append(h.keys, value)
	case "certificatefile":
		h.certificates = append(h.certificates, value)
	default:
		h.values[l.key] = value
	}
	return true
}

// has reports whether a setting would change nothing any more.
func (h *host) has(l *line) bool {
	switch l.key {
	case "identityfile":
		return len(h.keys) >= maxKeys || slices.Contains(h.keys, l.args[0])
	case "certificatefile":
		return len(h.certificates) >= maxKeys || slices.Contains(h.certificates, l.args[0])
	case "proxycommand":
		// The first of the two counts. But ssh takes a ProxyCommand after "ProxyJump none".
		if set(h.values["proxyjump"]) {
			return true
		}
	case "proxyjump":
		if h.values["proxycommand"] != "" {
			return true
		}
	}
	return h.values[l.key] != ""
}

// note remembers a condition that only ssh can decide, if it would change where a connection leads or how it signs in.
func (h *host) note(l *line, condition string) {
	if h.has(l) {
		return
	}
	switch l.key {
	case "canonicaldomains", "canonicalizehostname", "canonicalizemaxdots", "canonicalizepermittedcnames", "globalknownhostsfile",
		"hostkeyalias", "knownhostscommand", "revokedhostkeys", "userknownhostsfile":
		h.openKeys = true
	case "hostname", "user", "port", "identityfile", "identitiesonly", "identityagent", "certificatefile", "proxyjump", "proxycommand",
		"pubkeyauthentication", "preferredauthentications":
	default:
		return
	}
	if len(h.open) < maxKeys && !slices.Contains(h.open, condition) {
		h.open = append(h.open, condition)
	}
}

// undecided is the block of a condition that only ssh can decide.
func (r *reader) undecided(l *line, what string) block {
	r.steps -= 20 * lineSteps // for the text
	return block{maybe, fmt.Sprintf("%s in %s", what, strings.ToLower(l.String()[:1])+l.String()[1:])}
}

// match decides a Match line. A condition that does not fit is stronger than one that only ssh can decide.
func (r *reader) match(h *host, l *line) block {
	result := block{}
	if len(l.when) > 0 {
		result.answer = yes
	}
	for _, c := range l.when {
		r.steps -= lineSteps
		is := maybe
		switch c.key {
		case "all":
			is = yes
		case "canonical", "final":
			is = sure(h.second)
		case "originalhost":
			is = sure(r.fits(c.patterns, h.lower))
		case "host":
			is = r.named(h, c.patterns, cmp.Or(strings.ToLower(h.address), h.lower))
		case "user":
			user := h.values["user"]
			if user == "" {
				user = r.User
			}
			is = sure(r.fits(c.patterns, user))
		case "localuser":
			is = sure(r.fits(c.patterns, r.User))
		}
		switch {
		case is == maybe:
			if result.answer == yes {
				result = r.undecided(l, "Match "+c.key)
			}
		case (is == yes) == c.not:
			return block{}
		}
	}
	return result
}

func sure(is bool) answer {
	if is {
		return yes
	}
	return no
}

// named reports whether the name of the server fits. Only ssh can tell it if that depends on the full name.
func (r *reader) named(h *host, patterns []string, name string) answer {
	if h.anyName {
		return maybe
	}
	is := r.fits(patterns, name)
	for _, full := range h.full {
		if r.fits(patterns, full) != is {
			return maybe
		}
	}
	return sure(is)
}

// fits reports whether a name fits one of the patterns, and none of those with a ! before them.
func (r *reader) fits(patterns []string, name string) bool {
	fits := false
	for _, p := range patterns {
		p, not := strings.CutPrefix(p, "!")
		if !r.like(p, name) {
			continue
		}
		if not {
			return false
		}
		fits = true
	}
	return fits
}

// like knows only * and ?, as ssh does.
func (r *reader) like(pattern, name string) bool {
	star, mark, i, j := -1, 0, 0, 0
	for r.steps--; j < len(name) && r.steps >= 0; r.steps-- {
		switch {
		case i < len(pattern) && pattern[i] == '*':
			star, mark = i, j
			i++
		case i < len(pattern) && (pattern[i] == '?' || pattern[i] == name[j]):
			i++
			j++
		case star >= 0:
			mark++
			i, j = star+1, mark
		default:
			return false
		}
	}
	for i < len(pattern) && pattern[i] == '*' {
		i++
		r.steps--
	}
	return i == len(pattern)
}
