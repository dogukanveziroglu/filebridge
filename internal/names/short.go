package names

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// CanBeShort reports whether a name can be the second one that Windows gives to something for old programs, such as LONGNA~1.TXT for "long
// name.text". No list shows those, but they lead to the thing as its own name does. On a stick with FAT they can have letters such as Ö.
func CanBeShort(name string) bool {
	base, end, hasEnd := strings.Cut(name, ".")
	return base != "" && utf8.RuneCountInString(base) <= 8 && utf8.RuneCountInString(end) <= 3 && (end != "" || !hasEnd) && !strings.ContainsAny(name, ` "*+,/:;<=>?[\]|`) && !strings.Contains(end, ".")
}

// IsShortFor reports whether something with the name long, and with short as its second one, is found under name only because of that.
func IsShortFor(name, long, short string) bool {
	return short != "" && strings.EqualFold(name, short) && !strings.EqualFold(name, long)
}

// WithLongNames returns a full path of Windows without the short names on the way. real is where the system has the same thing. That can begin
// somewhere else, because a drive can stand for a shared folder, but it ends with the same names. If it does not, the path stays as it is.
func WithLongNames(path, real string) string {
	path = Usual(path)
	mine, its := strings.Split(path, `\`), strings.Split(real, `\`)
	for i := 1; i < len(mine) && i <= len(its); i++ {
		name, long := &mine[len(mine)-i], its[len(its)-i]
		switch {
		case strings.EqualFold(*name, long):
		case CanBeShort(*name) && strings.Contains(*name, "~"):
			*name = long
		default:
			return path
		}
	}
	return strings.Join(mine, `\`)
}

// ShortName is the error of a look for a name that is only the short one of something, such as LONGNA~1.TXT for "long name.txt" on Windows. No
// list shows it, and whoever has a file with that name, for example on a server, does not mean this one. So nothing may replace, delete or
// rename it, and nothing else can have the name as long as it is there.
type ShortName struct{ Name, Long string }

func (s ShortName) Error() string {
	return fmt.Sprintf("%q is the short name that Windows has given to %q, so nothing else there can be called so; if you mean that one, write its own name", s.Name, s.Long)
}
