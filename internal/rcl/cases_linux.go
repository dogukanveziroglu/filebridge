package rcl

import "golang.org/x/sys/unix"

// isOnDiskWithoutCase is for an empty folder. FAT and exFAT never have two names that differ only in case, and of the share of another computer nobody can say
// it, but nearly all of them are like that.
func isOnDiskWithoutCase(folder string) bool {
	var disk unix.Statfs_t
	if unix.Statfs(folder, &disk) != nil {
		return false
	}
	switch uint32(disk.Type) {
	case unix.MSDOS_SUPER_MAGIC, unix.EXFAT_SUPER_MAGIC, unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC:
		return true
	}
	return false
}
