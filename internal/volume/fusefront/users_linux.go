package fusefront

import (
	"bytes"
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// users returns the programs of this user that use one of some places. It asks no file system, and so it also works while a server does not
// answer.
func users(places ...string) []wire.Program {
	programs := make(chan wire.Program)
	go func() {
		defer close(programs)
		all, _ := os.ReadDir("/proc")
		for _, p := range all {
			pid, err := strconv.Atoi(p.Name())
			if err != nil || !uses(filepath.Join("/proc", p.Name()), places) {
				continue
			}
			name, _ := os.ReadFile(filepath.Join("/proc", p.Name(), "comm"))
			programs <- wire.Program{PID: pid, Name: cmp.Or(strings.TrimSpace(string(name)), "?")}
		}
	}()
	var found []wire.Program
	defer func() { slices.SortFunc(found, func(a, b wire.Program) int { return a.PID - b.PID }) }()
	for end := time.After(statLimit); ; { // the list of what a program has mapped can wait for that program
		select {
		case p, ok := <-programs:
			if !ok {
				return found
			}
			found = append(found, p)
		case <-end:
			go func() {
				for range programs {
				}
			}()
			return found
		}
	}
}

// uses reports whether a program of this user has something open or mapped at one of these places, or stands in it.
func uses(proc string, places []string) bool {
	info, err := os.Stat(proc)
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return false
	}
	isThere := func(name string) bool {
		return slices.ContainsFunc(places, func(place string) bool { return name == place || strings.HasPrefix(name, place+"/") })
	}
	links := []string{proc + "/cwd", proc + "/root"}
	files, _ := os.ReadDir(proc + "/fd")
	for _, f := range files {
		links = append(links, proc+"/fd/"+f.Name())
	}
	for _, l := range links {
		if to, err := os.Readlink(l); err == nil && isThere(to) {
			return true
		}
	}
	maps, _ := os.ReadFile(proc + "/maps")
	for line := range bytes.Lines(maps) {
		// Five words, and then the path. The system writes the end of a line in it as three octal digits.
		if at := bytes.IndexByte(line, '/'); at >= 0 && isThere(strings.ReplaceAll(strings.TrimSuffix(string(line[at:]), "\n"), `\012`, "\n")) {
			return true
		}
	}
	return false
}
