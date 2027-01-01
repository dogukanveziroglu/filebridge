//go:build !darwin

package copies

// leaveOutOfBackups does nothing here. The programs for backups on Linux look for the file CACHEDIR.TAG if they are told to, and on Windows only an administrator can say
// what a backup leaves out.
func leaveOutOfBackups(string) {}
