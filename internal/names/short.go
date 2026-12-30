package names

import "strings"

// CanBeShort reports whether a name can be the second one that Windows gives to something for old programs, such as LONGNA~1.TXT for "long
// name.text". No list shows those, but they lead to the thing as its own name does.
func CanBeShort(name string) bool {
	base, end, hasEnd := strings.Cut(name, ".")
	return base != "" && len(base) <= 8 && len(end) <= 3 && (end != "" || !hasEnd) && !strings.ContainsAny(name, ` "*+,/:;<=>?[\]|`) && !strings.Contains(end, ".")
}

// IsShortFor reports whether something with the name long, and with short as its second one, is found under name only because of that.
func IsShortFor(name, long, short string) bool {
	return short != "" && strings.EqualFold(name, short) && !strings.EqualFold(name, long)
}
