package nfsfront

import "github.com/dogukanveziroglu/filebridge/internal/nfs3"

// who may ask for something. The system names whoever asks, and does not let him name somebody else.
type who int

const (
	onlyUser who = iota // that of this engine
	alsoRoot
	everybody // who has a name
)

// mayAsk says it for each procedure, and what is missing here nobody may. The client does not ask for every right before it does something: root could delete and
// rename as soon as he could go through a folder (tried).
//
// Root goes through folders by name, because Finder needs that: before it copies or deletes a folder, filecoordinationd looks at its path. See Access too.
//
// What belongs to a file that is open already is for everybody. This user can have opened it for a program of somebody else, as in "sudo dmesg >log". The client
// named this user for what such a program wrote, also with an fsync, and the program for the attributes (tried). What comes through a mapped file has the name of
// the first program that has mapped it, also for all later ones (read: ubc_setcred, nfs_vnop_pagein), so a refusal could lose what this user writes. It would keep
// nobody out: whoever opens a file by its name hears from Access that he may not, and so does whoever maps one that he was given (tried). The last three are
// about the whole volume, and the client can ask for them in the name of whoever comes first.
//
// Root gets the tags and comments of a file all the same: for these, the client asks for no right, see docs/design/volumes.md, section 12, "Rights".
var mayAsk = map[string]who{
	"LOOKUP": alsoRoot,

	"GETATTR": everybody, "ACCESS": everybody, "READ": everybody, "WRITE": everybody, "COMMIT": everybody,
	"FSSTAT": everybody, "FSINFO": everybody, "PATHCONF": everybody,

	"READLINK": onlyUser, "READDIR": onlyUser, "READDIRPLUS": onlyUser,
	"SETATTR": onlyUser, "CREATE": onlyUser, "MKDIR": onlyUser, "SYMLINK": onlyUser, "MKNOD": onlyUser,
	"REMOVE": onlyUser, "RMDIR": onlyUser, "RENAME": onlyUser, "LINK": onlyUser,
}

var _ nfs3.Gate = (*handler)(nil)

// May implements nfs3.Gate.
func (h *handler) May(by *nfs3.Caller, procedure string) bool {
	who, isKnown := mayAsk[procedure]
	switch {
	case by == nil || !isKnown:
		return false
	case h.isOurs(by):
		return true
	}
	return who == everybody || who == alsoRoot && by.UID == 0
}
