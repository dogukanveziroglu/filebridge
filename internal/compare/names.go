package compare

import (
	"strings"
	"unicode/utf8"

	"github.com/dogukanveziroglu/filebridge/internal/names"
)

// Key makes the key of a name, as names.Key does. ignoreCase: one of the two sides takes names for one that differ only in case, or nobody
// knows it (IgnoreCase and CaseUnknown in queue.Names). Bytes that are not UTF-8 stay as they are, or two such names would be one. A ／ is the
// same with and without a quote sign in front, because each side writes it in its own way (queue.Names.Slash).
func Key(ignoreCase bool) func(name string) string {
	return func(name string) string {
		name = names.WriteSlash(name, "／")
		if utf8.ValidString(name) {
			return names.Key(name, ignoreCase)
		}
		var key strings.Builder
		for name != "" {
			// names.Key would write the same sign for each of these bytes.
			bad := strings.IndexFunc(name, func(r rune) bool { return r == utf8.RuneError })
			if bad < 0 {
				bad = len(name)
			}
			key.WriteString(names.Key(name[:bad], ignoreCase))
			_, size := utf8.DecodeRuneInString(name[bad:])
			key.WriteString(name[bad : bad+size])
			name = name[bad+size:]
		}
		return key.String()
	}
}
