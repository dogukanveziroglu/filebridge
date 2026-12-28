package sshconfig

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// host is what ssh would use for one name.
type host struct {
	name         string
	lower        string            // the name in lower case
	address      string            // "" if only ssh could tell it
	port         string            // "" if it is none
	values       map[string]string // of each setting, the first one that fits
	keys         []string          // all of them count, as they stand there
	certificates []string
	open         []string // the conditions that only ssh could decide, and that would change something
	openKeys     bool     // one of them would change which key of the server ssh accepts
	second       bool     // this is the second pass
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

func (r *reader) resolve(name string) *host {
	h := &host{name: name, lower: strings.ToLower(name), values: map[string]string{}}
	h.address = r.address(h)
	all := func() {
		r.apply(h, r.lines, block{answer: yes})
		r.apply(h, r.system, block{answer: yes})
	}
	all()
	if r.final {
		// ssh reads everything once more, with the address in the place of the name, also for Host. What it has already stays.
		h.values["hostname"] = strings.ReplaceAll(h.address, "%", "%%")
		h.second = true
		all()
	}
	h.port = port(h.values["port"])
	return h
}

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
			now = block{}
			if r.fits(l.args, name) {
				now = outer
			} else {
				i = l.next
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
	value := l.args[0]
	switch l.key {
	case "identityfile":
		if len(h.keys) < maxKeys && !slices.Contains(h.keys, value) {
			h.keys = append(h.keys, value)
		}
		return true
	case "certificatefile":
		if len(h.certificates) < maxKeys && !slices.Contains(h.certificates, value) {
			h.certificates = append(h.certificates, value)
		}
		return true
	}
	if h.has(l.key) {
		return false
	}
	h.values[l.key] = value
	return true
}

func (h *host) has(key string) bool {
	switch key {
	case "identityfile", "certificatefile":
		return false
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
	return h.values[key] != ""
}

// note remembers a condition that only ssh can decide, if it would change where a connection leads or how it signs in.
func (h *host) note(l *line, condition string) {
	switch l.key {
	case "hostkeyalias", "revokedhostkeys", "userknownhostsfile":
		h.openKeys = h.openKeys || !h.has(l.key)
	}
	switch l.key {
	case "hostname", "user", "port", "identityfile", "certificatefile", "proxyjump", "proxycommand", "pubkeyauthentication",
		"preferredauthentications", "userknownhostsfile", "hostkeyalias", "revokedhostkeys":
		if !h.has(l.key) && len(h.open) < maxKeys && !slices.Contains(h.open, condition) {
			h.open = append(h.open, condition)
		}
	}
}

// match decides a Match line. A condition that does not fit is stronger than one that only ssh can decide.
func (r *reader) match(h *host, l *line) block {
	result := block{}
	if len(l.when) > 0 {
		result.answer = yes
	}
	for _, c := range l.when {
		r.steps -= lineSteps
		var is bool
		switch c.key {
		case "all":
			is = true
		case "canonical", "final":
			is = h.second
		case "originalhost":
			is = r.fits(c.patterns, h.lower)
		case "host":
			is = r.fits(c.patterns, cmp.Or(strings.ToLower(h.address), h.lower))
		case "user":
			user := h.values["user"]
			if user == "" {
				user = r.User
			}
			is = r.fits(c.patterns, user)
		case "localuser":
			is = r.fits(c.patterns, r.User)
		default:
			if result.answer == yes {
				r.steps -= 20 * lineSteps // for the text
				result = block{maybe, fmt.Sprintf("Match %s in %s", c.key, strings.ToLower(l.String()[:1])+l.String()[1:])}
			}
			continue
		}
		if is == c.not {
			return block{}
		}
	}
	return result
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
