package fusefront

import "strings"

// IsKept implements volume.Writing.IsKept: whether a name stays on this computer. These are the lock files of office programs, which say
// who has a document open. The list has only names that no program uses on the way to a real one: what is written as "._a.XXXXXX" by
// rsync gets the name "a" afterwards.
func IsKept(name string) bool {
	return strings.HasPrefix(name, ".~lock.") && strings.HasSuffix(name, "#") || strings.HasPrefix(name, "~$")
}
