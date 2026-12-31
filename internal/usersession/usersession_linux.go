// Package usersession finds what belongs to the session of the user, also for a program that was started outside of it: by cron, over SSH, or by
// a service. Such a program has neither XDG_RUNTIME_DIR nor DBUS_SESSION_BUS_ADDRESS, but the system keeps both at the same place for everybody.
package usersession

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// base is where systemd-logind and elogind make a folder for each user who has signed in. Tests change it.
var base = "/run/user"

var errNoBus = errors.New("no desktop of this user is signed in, so there is no session bus")

// Folder returns the runtime folder of the user, or "" if there is none. It is the one that XDG_RUNTIME_DIR names in a session. One that belongs
// to somebody else, or that others can change, does not count.
func Folder() string {
	dir := filepath.Join(base, strconv.Itoa(os.Geteuid()))
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() || !isOurs(info) {
		return ""
	}
	return dir
}

// Bus returns the address of the session bus. If the environment names one, it is that one and no other, also if it does not answer: whoever
// has set it has chosen it.
func Bus() (address string, err error) {
	if address := os.Getenv("DBUS_SESSION_BUS_ADDRESS"); address != "" && address != "autolaunch:" {
		return address, nil
	}
	dir := Folder()
	if dir == "" {
		return "", errNoBus
	}
	bus := filepath.Join(dir, "bus")
	// A key goes over it, so nobody else may answer there.
	if info, err := os.Lstat(bus); err != nil || info.Mode().Type() != fs.ModeSocket || !isOwned(info) {
		return "", errNoBus
	}
	return "unix:path=" + bus, nil
}

func isOwned(info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid())
}

func isOurs(info fs.FileInfo) bool { return isOwned(info) && info.Mode().Perm()&0o022 == 0 }
