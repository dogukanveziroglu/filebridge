package nfs3

import (
	"errors"
	"slices"
)

// mount answers the calls of the program MOUNT, which gives a handle for a path. macOS says goodbye in version 1, also for a mount of NFS 3
// (measured).
func (c *conn) mount(ask *call, isTooMuch bool) {
	if ask.version < 1 || ask.version > 3 {
		c.send(ask.none(versionMismatch, 1, 3))
		return
	}
	switch ask.number {
	case 0, 4: // nothing, and goodbye for all paths of a computer
		c.send(ask.none(0))
	case 1:
		if ask.version != 3 {
			c.send(ask.none(procedureUnavailable))
			return
		}
		ask.procedure = &procedure{name: "MNT", run: (*call).mountPath}
		if isTooMuch {
			ask.begin()
			ask.fail(ErrServerFault)
			c.send(ask.end())
			return
		}
		// Nobody gets this answer a second time, also not the client that has lost it. It has the handle that opens everything, and what one
		// needs for the same question is no secret: the table of mounts shows the path to all users, and the numbers of the calls go up by
		// one for the whole computer.
		c.answer(ask)
	case 2, 5: // Who has mounted what, and what there is to mount. The path is a secret, so nobody hears of any.
		c.send(ask.none(0, 0))
	case 3:
		path := ask.in.bytes(mostPath)
		if ask.in.isBad {
			c.send(ask.none(garbageArguments))
			return
		}
		c.s.handler.Unmounted(string(path))
		c.send(ask.none(0))
	default:
		c.send(ask.none(procedureUnavailable))
	}
}

func (c *call) mountPath() {
	path := c.in.bytes(mostPath)
	if c.isRefused(OK) {
		return
	}
	root, err := c.to.Mount(c.ctx, c.by, string(path))
	if err == nil {
		err = checkHandle(root)
	}
	// The program has only some of the errors.
	known := []Status{ErrPerm, ErrNoEnt, ErrIO, ErrAcces, ErrNotDir, ErrInval, ErrNameTooLong, ErrNotSupp, ErrServerFault}
	if s, ok := errors.AsType[Status](err); ok && !slices.Contains(known, s) && s != OK {
		err = ErrServerFault
	}
	if c.ends(err) {
		c.out.string(string(root))
		c.out.uint32(1) // one way to say who asks
		c.out.uint32(authSys)
	}
}
