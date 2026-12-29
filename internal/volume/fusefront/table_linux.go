package fusefront

import (
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// The type of our mounts, and the beginning of their source. With this type, file managers and GLib take a volume for a remote folder and
// make no thumbnails, which would download every picture. updatedb leaves it out for the same reason.
const (
	mountType = "sshfs"
	source    = "filebridge:"
)

// entry is a line of the table of mounts. Reading the table asks no file system, so nothing can hang there.
type entry struct {
	id, parent string
	number     uint32 // of the device, which is that of the FUSE connection
	at         string
	isOurs     bool // made by filebridge, by this engine or another one
	isPart     bool // only a folder of the mount is there
}

// table returns all mounts that this process sees. Of several at one place, the last one is on top.
func table() ([]entry, error) {
	text, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, wire.Errorf(wire.CodeInternal, "Nobody can say what is mounted on this computer: %w", err)
	}
	return parseTable(string(text)), nil
}

func parseTable(text string) (all []entry) {
	// The system writes the characters that would end a word or a line as three octal digits.
	plain := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.Lines(text) {
		before, after, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " - ")
		words, kind := strings.Split(before, " "), strings.Split(after, " ")
		if len(words) < 5 || len(kind) < 2 {
			continue
		}
		e := entry{id: words[0], parent: words[1], at: plain.Replace(words[4]), isPart: words[3] != "/"}
		major, minor, _ := strings.Cut(words[2], ":")
		number, err := strconv.ParseUint(minor, 10, 32)
		if major == "0" && err == nil {
			e.number = uint32(number)
			e.isOurs = kind[0] == "fuse."+mountType && strings.HasPrefix(plain.Replace(kind[1]), source)
		}
		all = append(all, e)
	}
	return all
}

// find returns our mounts for which is says yes.
func find(is func(entry) bool) (ours []entry, err error) {
	for range 2 { // before Linux 5.8, a line can be missed while others come and go
		var all []entry
		all, err = table()
		for _, e := range all {
			if e.isOurs && is(e) {
				ours = append(ours, e)
			}
		}
		if err != nil || len(ours) > 0 {
			break
		}
	}
	return ours, err
}

// uncovered reports whether one of our mounts is still there. It is an error if somebody has mounted something on top of it, or on a folder
// above it. The path leads there, so an unmount would miss this mount, or hit what is at the same path there.
func uncovered(e entry) (isThere bool, err error) {
	left, err := find(func(l entry) bool { return l.id == e.id && l.number == e.number })
	if err != nil || len(left) == 0 {
		return false, err
	}
	all, err := table()
	if on := left[0].coveredAt(all); on != "" {
		return true, wire.Errorf(wire.CodeInUse, "Something else is mounted on top of %s. Unmount that first", on)
	}
	return true, err
}

// coveredAt returns the folder at which the path of a mount leads to another one, or "". The root folder never does: no path asks what is
// mounted there.
func (e entry) coveredAt(all []entry) string {
	here := e
	for range all { // from one mount to the one in which it is
		for _, a := range all {
			// Two in the same mount, one below the other: the upper one has come later, or the lower one would be in it.
			if a.parent == e.id && a.at == e.at || a.parent == here.parent && strings.HasPrefix(here.at, a.at+"/") {
				return a.at
			}
		}
		i := slices.IndexFunc(all, func(a entry) bool { return a.id == here.parent })
		if i < 0 || all[i] == here {
			break
		}
		here = all[i]
	}
	return ""
}
