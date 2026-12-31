//go:build unix

package rcl

import (
	"io/fs"
	"os/user"
	"strconv"
	"syscall"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// ownersOnDisk notes to whom something on this computer belongs.
func ownersOnDisk(info fs.FileInfo, i *wire.Info) {
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		i.Owner, i.Group = nameOfUser(strconv.FormatUint(uint64(s.Uid), 10)), nameOfGroup(strconv.FormatUint(uint64(s.Gid), 10))
		i.Read = saidTime(readAt(s))
	}
}

// nameOfUser and nameOfGroup return the number if this computer has no name for it.
func nameOfUser(id string) string {
	if u, err := user.LookupId(id); err == nil {
		return u.Username
	}
	return id
}

func nameOfGroup(id string) string {
	if g, err := user.LookupGroupId(id); err == nil {
		return g.Name
	}
	return id
}
