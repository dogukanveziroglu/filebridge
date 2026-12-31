package compare

import (
	"fmt"
	"strings"
)

// Trace is the same text for a file before and after it got another name at its side: its size with the stamp or the time. It is "" for an empty
// file, and without both.
func Trace(p Print) string {
	switch {
	case p.Size == nil || *p.Size == 0:
		return ""
	case p.Stamp != "":
		return fmt.Sprintf("%d stamp %s", *p.Size, p.Stamp)
	case p.Time != nil:
		return fmt.Sprintf("%d time %d %d", *p.Size, p.Time.Unix(), p.Time.Nanosecond())
	}
	return ""
}

// Renamed says whether two files of one side with the same trace are one, under its old and its new name. others is how many more files of this
// side have the same time, now or in the memory. Settling counts them, if there are such pairs, in one pass through the memory and the rows.
//
// Archives give one time to all of their files, and often a time of whole seconds. By size and time alone, a file of an update would be taken for
// another one that has gone, and its content would never be copied.
func Renamed(p Print, then, now string, others int64) bool {
	switch {
	case Trace(p) == "":
		return false
	case p.Stamp != "":
		return true
	case others > 0:
		return false
	}
	return p.Time.Nanosecond() != 0 || lastName(then) == lastName(now)
}

func lastName(path string) string { return path[strings.LastIndex(path, "/")+1:] }
