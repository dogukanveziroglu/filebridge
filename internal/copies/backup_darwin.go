package copies

import "golang.org/x/sys/unix"

// leaveOutOfBackups puts the mark on a folder that "tmutil addexclusion" puts there, which needs no administrator. Time Machine leaves it out then: everything
// in it is at the servers too. The value is a property list with one text, as the system writes it. Without the mark, a backup is only larger.
func leaveOutOfBackups(folder string) {
	const text = "com.apple.backupd"
	list := "bplist00" + "\x5f\x10" + string(rune(len(text))) + text + // one text of so many letters
		"\x08" + // where it is in the list
		"\x00\x00\x00\x00\x00\x00\x01\x01" + "\x00\x00\x00\x00\x00\x00\x00\x01" + "\x00\x00\x00\x00\x00\x00\x00\x00" + // how long numbers are, how many things there are, and which is the first
		"\x00\x00\x00\x00\x00\x00\x00" + string(rune(8+3+len(text))) // and where the places are
	_ = unix.Setxattr(folder, "com.apple.metadata:com_apple_backup_excludeItem", []byte(list), 0)
}
