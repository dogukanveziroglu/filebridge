//go:build unix

package imports

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/connection"
)

// othersCanChange reports whether a file belongs to another user than this one or root, and who else may write into it, or "".
func othersCanChange(info fs.FileInfo) (foreign bool, who string) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if ok {
		foreign = stat.Uid != 0 && int(stat.Uid) != os.Getuid()
	}
	switch mode := info.Mode().Perm(); {
	case mode&0o002 != 0:
		who = "every user of this computer"
	case mode&0o020 != 0 && !ok:
		who = "the group of the file"
	case mode&0o020 != 0 && !isOwnGroup(int(stat.Gid)):
		name := strconv.Itoa(int(stat.Gid))
		if group, err := user.LookupGroupId(name); err == nil {
			name = group.Name
		}
		who = fmt.Sprintf("the group %q", name)
	}
	return foreign, who
}

// isOwnGroup reports whether nobody but this user is in a group. Many systems give each user such a group, with the same name,
// and let it change all new files. ssh takes them there too, for example on Debian and Ubuntu. If the lists of this computer do
// not tell, as for users who come from a server, the answer is no.
func isOwnGroup(gid int) bool {
	owner, found := "", false
	for _, u := range accountsIn("passwd") { // name, password, number, number of the first group
		id, err := strconv.Atoi(u[2])
		first, err2 := strconv.Atoi(u[3])
		if err != nil || err2 != nil || first == gid && id != os.Getuid() {
			return false
		}
		if first == gid {
			owner = u[0]
		}
	}
	for _, g := range accountsIn("group") { // name, password, number, members
		id, err := strconv.Atoi(g[2])
		if err != nil {
			return false
		}
		if id == gid {
			if found = g[0] == owner && (g[3] == "" || g[3] == owner); !found {
				return false
			}
		}
	}
	return found
}

// accountsIn returns the first four parts of each line of a list. In a line that leads to another list, the numbers are empty.
func accountsIn(list string) (all [][]string) {
	data, _, err := connection.ReadUsual(filepath.Join(accounts, list), maxFile)
	if err != nil {
		return nil
	}
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && line[0] != '#' {
			all = append(all, append(strings.Split(line, ":"), "", "", "", "")[:4:4])
		}
	}
	return all
}
