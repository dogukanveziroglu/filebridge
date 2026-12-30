package vault

import (
	"fmt"
	"slices"
	"strings"
)

// This file has the rules of Windows for a key file. They ask nobody, so their tests run everywhere.

// accessList says who may do what with a file on Windows. Users and groups are SIDs, as in "S-1-5-18".
type accessList struct {
	owner string
	// isOpen says that the file has no list, and then everybody may do everything with it, as on a stick with FAT.
	isOpen bool
	lines  []accessLine
}

type accessLine struct {
	who  string
	mask uint32
	// denies says that the line only takes something away, and isUnknown that nobody here can read it.
	denies, isUnknown bool
	// isForNew says that the line counts only for what somebody makes in a folder.
	isForNew bool
}

// ofFolder returns the list of a folder as that of everything in it, also of what comes later. Only the line that gives a new thing to whoever makes
// it does not count there.
func (l accessList) ofFolder() accessList {
	l.lines = slices.Clone(l.lines)
	for i, line := range l.lines {
		l.lines[i].isForNew = line.isForNew && line.who == sidMaker
	}
	return l
}

// Both can read everything on the computer in any case, as root can elsewhere.
const (
	sidSystem         = "S-1-5-18"
	sidAdministrators = "S-1-5-32-544"
	sidOwner          = "S-1-3-4" // whoever is the owner
	sidMaker          = "S-1-3-0" // whoever makes something in a folder, only in lines for new things
)

// harmless are the rights to see that a file is there, how large it is and who may use it.
const harmless = 0x00020000 | 0x00100000 | 0x0080 | 0x0008 // READ_CONTROL, SYNCHRONIZE, FILE_READ_ATTRIBUTES, FILE_READ_EA

// others returns everybody but this user, the administrators and the system who can read or change the file, or give themselves the right
// to it. A line that takes rights away does not count, so in a doubt this says one too many.
func (l accessList) others(user string) (who []string) {
	for _, line := range l.lines {
		switch {
		case line.isForNew, line.denies:
			continue
		case line.isUnknown:
			who = append(who, "somebody whom filebridge does not know")
			continue
		case line.mask&^harmless == 0, isAllowed(line.who, user), line.who == sidOwner:
			continue
		case strings.HasPrefix(line.who, "S-1-15-2-"), strings.HasPrefix(line.who, "S-1-15-3-"):
			// Programs from the store and what they may do. Such a line gives nothing to anybody who is not allowed by another one too.
			continue
		}
		if !slices.Contains(who, line.who) {
			who = append(who, line.who)
		}
	}
	return who
}

func isAllowed(who, user string) bool {
	return who == user || who == sidAdministrators || who == sidSystem
}

// check returns an error if anybody but this user, the administrators and the system can read or change the key file at path. name returns
// what people call a user or a group.
func (l accessList) check(path, user string, name func(sid string) string) error {
	if l.isOpen {
		return fmt.Errorf("the key file %s is open to all users, because its disk does not keep who may read it, so it is not used", path)
	}
	// What an administrator makes can belong to all of them.
	if !isAllowed(l.owner, user) {
		return fmt.Errorf("the key file %s belongs to another user (%s), so it is not used", path, name(l.owner))
	}
	others := l.others(user)
	if len(others) == 0 {
		return nil
	}
	for i, sid := range others {
		others[i] = name(sid)
	}
	return fmt.Errorf("the key file %s is open to other users (%s), so it is not used. Only its owner, the administrators and the system may have access", path, strings.Join(others, ", "))
}
