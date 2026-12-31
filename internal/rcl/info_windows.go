package rcl

import (
	"io/fs"
	"syscall"
	"time"

	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// ownersOnDisk notes when something was made. To whom it belongs is a list there, and nobody has asked for that so far.
func ownersOnDisk(info fs.FileInfo, i *wire.Info) {
	if s, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		i.Created, i.Read = saidTime(time.Unix(0, s.CreationTime.Nanoseconds())), saidTime(time.Unix(0, s.LastAccessTime.Nanoseconds()))
	}
}
