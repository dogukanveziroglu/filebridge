package nfsfront

import (
	"os"
	"strconv"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// line is one of the table of mounts.
type line struct {
	kind, from, at string
	number         uint32 // of the device. The system gives it again only after 65,535 others.
	owner          uint32 // who has mounted it

	// isOurs says that filebridge has made it for this user, this engine or another one. The mounts of other users are left alone.
	isOurs bool
	pid    int
	socket string
}

// understood fills in what the source says: "<socket>:/word". Everybody on this computer can read it, and nobody can come to the socket.
func (l line) understood() line {
	rest, ok := strings.CutPrefix(l.from, "<")
	socket, _, ok2 := strings.Cut(rest, ">:/")
	if pid := ownerOf(socket); ok && ok2 && pid > 0 && l.kind == "nfs" && l.owner == uint32(os.Geteuid()) {
		l.isOurs, l.pid, l.socket = true, pid, socket
	}
	return l
}

// indexOf returns where the table has one of our mounts, or -1. No two have the same source.
func indexOf(all []line, from string) int {
	for i, l := range all {
		if l.isOurs && l.from == from {
			return i
		}
	}
	return -1
}

// coveredAt returns the folder at which a path leads to another mount than to that with a number in the table, or "". What has come later at the same path,
// or above it, is on top. An unmount would hit that one.
func coveredAt(all []line, i int, at string) string {
	for _, later := range all[i+1:] {
		for path := at; ; {
			if volume.SamePlace(later.at, path) {
				return later.at
			}
			up := strings.LastIndexByte(path, '/')
			if up <= 0 {
				break
			}
			path = path[:up]
		}
	}
	return ""
}

// programsIn reads what lsof writes with -Fpc: a line "p123" for each program, "csleep" for its name, and "f3" for each file.
func programsIn(said string) (all []wire.Program) {
	for l := range strings.Lines(said) {
		l = strings.TrimRight(l, "\n")
		if l == "" {
			continue
		}
		switch text := l[1:]; l[0] {
		case 'p':
			if pid, err := strconv.Atoi(text); err == nil {
				all = append(all, wire.Program{PID: pid, Name: "?"})
			}
		case 'c':
			if len(all) > 0 && text != "" {
				all[len(all)-1].Name = text
			}
		}
	}
	return all
}
