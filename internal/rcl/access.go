package rcl

import (
	"strconv"
	"strings"
)

// sameAccess reports whether two access lists of Windows allow the same. They are written as Windows does it, such as
// "D:AI(A;ID;FA;;;SY)(A;ID;FR;;;BU)". Whether a line comes from the folder is no difference for the file that has it.
func sameAccess(one, other string) bool {
	lines := func(list string) string {
		_, list, _ = strings.Cut(list, "(")
		return strings.NewReplacer(";ID;", ";;").Replace(list)
	}
	return one != "" && other != "" && strings.Contains(one, "NO_ACCESS_CONTROL") == strings.Contains(other, "NO_ACCESS_CONTROL") && lines(one) == lines(other)
}

// isNoWider reports whether a file with the access list now is open to nobody who may not do the same with one that has the list was. me is the
// user, who writes the content and owns the file in any case. A list with something in it that nobody here has read about counts as wider.
func isNoWider(was, now, me string) bool {
	if sameAccess(was, now) {
		return true
	}
	before, wasRead := accessLinesOf(was)
	after, isRead := accessLinesOf(now)
	if !wasRead || !isRead {
		return false
	}
	masks := func(lines []accessLine, denies bool) map[string]uint32 {
		all := map[string]uint32{}
		for _, line := range lines {
			if line.denies == denies {
				all[line.who] |= line.mask
			}
		}
		return all
	}
	allowed, denied := masks(before, false), masks(after, true)
	for who, mask := range masks(after, false) {
		if who != me && mask&^allowed[who] != 0 {
			return false
		}
	}
	for who, mask := range masks(before, true) {
		if who != me && mask&^denied[who] != 0 {
			return false
		}
	}
	// Windows stops at the first line that decides, so what is denied counts only before everything that is allowed.
	for i, line := range after {
		if line.denies && i > 0 && !after[i-1].denies {
			return false
		}
	}
	return true
}

// accessLine is one line of an access list that is about the file itself.
type accessLine struct {
	denies bool
	mask   uint32
	who    string
}

// The rights of a file as Windows writes them in an access list if it has a name for them. All others are a number.
var accessRights = map[string]uint32{
	"FA": 0x1f01ff, "FR": 0x120089, "FW": 0x120116, "FX": 0x1200a0, "GA": 0x10000000, "GX": 0x20000000, "GW": 0x40000000, "GR": 0x80000000,
	"SD": 0x10000, "RC": 0x20000, "WD": 0x40000, "WO": 0x80000,
	"CC": 0x1, "DC": 0x2, "LC": 0x4, "SW": 0x8, "RP": 0x10, "WP": 0x20, "DT": 0x40, "LO": 0x80, "CR": 0x100,
}

// accessLinesOf takes a list apart. ok is false if there is none, or a line of another kind.
func accessLinesOf(list string) (lines []accessLine, ok bool) {
	if !strings.HasPrefix(list, "D:") || strings.Contains(list, "NO_ACCESS_CONTROL") {
		return nil, false
	}
	_, rest, _ := strings.Cut(list, "(")
	for text := range strings.SplitSeq(strings.TrimSuffix(rest, ")"), ")(") {
		if text == "" {
			continue
		}
		parts := strings.Split(text, ";") // the kind, how it is inherited, the rights, two numbers of other things, and the account
		if len(parts) != 6 || parts[0] != "A" && parts[0] != "D" || parts[3]+parts[4] != "" {
			return nil, false
		}
		if strings.Contains(parts[1], "IO") { // only for what is in a folder
			continue
		}
		line := accessLine{denies: parts[0] == "D", who: parts[5]}
		if number, err := strconv.ParseUint(parts[2], 0, 32); err == nil {
			line.mask = uint32(number)
		} else {
			for name := parts[2]; name != ""; name = name[2:] {
				if len(name) < 2 || accessRights[name[:2]] == 0 {
					return nil, false
				}
				line.mask |= accessRights[name[:2]]
			}
		}
		lines = append(lines, line)
	}
	return lines, true
}
