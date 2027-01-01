package winfspfront

import (
	"regexp"
	"strings"

	"github.com/dogukanveziroglu/filebridge/internal/volume"
)

// This file reads what Windows says about its drives. Only drives_windows.go asks.

// far is what Windows has behind the drive of a shared folder, such as \Device\LanmanRedirector\;S:000000000004c1d2\server\share.
var far = regexp.MustCompile(`^\\Device\\[^;]*\\;[A-Za-z]:[0-9A-Fa-f]*(\\.+)$`)

// ofOurs reports whether an engine of filebridge has made a drive, by its target.
func ofOurs(target string) bool {
	return strings.HasPrefix(target, `\Device\Volume{`) && strings.Contains(target, `}\filebridge\`)
}

// deviceOf returns what an engine has made behind its drive, by the target. It exists only as long as that engine.
func deviceOf(target string) string {
	device, _, _ := strings.Cut(target, `}\`)
	return device + "}"
}

// leadsTo returns the path for which a drive stands, by its target, or "" if it is one of its own.
func leadsTo(target string) string {
	if to, isOther := strings.CutPrefix(target, `\??\`); isOther { // by subst
		if len(to) > 4 && strings.EqualFold(to[:4], `UNC\`) {
			return `\\` + to[4:]
		}
		return to
	}
	if found := far.FindStringSubmatch(target); found != nil {
		return `\` + found[1]
	}
	if ofOurs(target) { // whoever knows the drive of an engine by its letter does not need this
		return `\\?\GLOBALROOT` + target
	}
	return ""
}

// whatIs says for the user what is behind a drive, by its target.
func whatIs(target string) string {
	switch to := leadsTo(target); {
	case ofOurs(target):
		return "a drive that another engine of filebridge shows"
	case strings.HasPrefix(to, `\\`):
		return "the drive of the shared folder " + to
	case to != "":
		return "another name for " + to
	case strings.HasPrefix(target, `\Device\CdRom`):
		return "a drive for CDs of this computer"
	}
	return "a disk of this computer"
}

// drivesFrom puts together what the system says: the targets of the drives that are there, the shared folders that it connects again when
// somebody signs in, and the drives of the disks that it has seen.
func drivesFrom(targets, shared map[string]string, seen map[string]bool) map[string]volume.Drive {
	all := map[string]volume.Drive{}
	for drive := range seen {
		all[drive] = volume.Drive{What: "a disk that is not connected now", IsAway: true}
	}
	for drive, to := range shared {
		all[drive] = volume.Drive{What: "the shared folder " + to, IsAway: true, IsKept: true}
	}
	for drive, target := range targets {
		all[drive] = volume.Drive{What: whatIs(target)}
	}
	return all
}
