package nfsfront

import (
	"os"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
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

// exportOf returns what no other mount has of a source: everything up to the random word. The name behind it is only for Finder, and the system may write
// its letters in another way.
func exportOf(from string) string {
	server, path, isWhole := strings.Cut(from, ">:/")
	if !isWhole {
		server, path = "", strings.TrimPrefix(from, "/")
	}
	word, _, _ := strings.Cut(path, "/")
	return server + ">:/" + word
}

// indexOf returns where the table has one of our mounts, or -1. No two have the same source.
func indexOf(all []line, from string) int {
	for i, l := range all {
		if l.isOurs && exportOf(l.from) == exportOf(from) {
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
