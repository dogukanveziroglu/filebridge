package engine

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/dogukanveziroglu/filebridge/internal/api"
	"github.com/dogukanveziroglu/filebridge/internal/drops"
	"github.com/dogukanveziroglu/filebridge/internal/rcl"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

// This file joins the drops to the rest of the engine. See docs/design/browser.md, section 3, "Files from the desktop".

var _ drops.Queue = (*transfers)(nil)

// incomingFolder is where the files are that a page hands over, or "" if this user has no home folder. It is beside the folders of the
// volumes and not in one of the engine, because no transfer may read there. home is the one that was chosen with --home.
func incomingFolder(home string) string {
	if home == "" {
		home = volumesFolder()
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".incoming")
}

// onThisComputer is the place of a file in the built-in connection. One that is on none of its drives keeps its full path, so that whoever uses
// it hears why that is no place.
func (c *realCore) onThisComputer(file string) wire.Location {
	if at, ok := c.runtime.FromDisk(file); ok {
		return at
	}
	return wire.Location{Connection: wire.LocalID, Path: filepath.ToSlash(file)}
}

func (c *realCore) openDrops(logger *slog.Logger, folder, stateDir string) (*drops.Service, error) {
	if real, err := filepath.EvalSymlinks(stateDir); err == nil { // or an engine that was started with another path to it has other drops
		stateDir = real
	}
	return drops.Open(context.Background(), drops.Config{
		Folder: folder,
		State:  stateDir,
		Queue:  &transfers{c.queue, c, c.queue},
		Logger: logger,
		At:     c.onThisComputer,
		Check: func(path string) error {
			switch {
			case path == "":
				return refuseNew(wire.CodeBadRequest, "the path is missing")
			case isReserved(path):
				return refuseNew(wire.CodeBadRequest, "%s", reservedText(path))
			}
			return checkFolder("path", path)
		},
		MayUse: func() error {
			if behind := c.files.own.shown.behind(); behind != nil {
				if v, _, ok := behind(folder); ok {
					return wire.Errorf(wire.CodeCannotWrite, "filebridge would keep the files in %s until they are copied, but “%s” is shown there. Show it in another folder, or copy the files from a pane.", folder, v.Name)
				}
			}
			return nil
		},
		Room:     rcl.RoomOnDisk,
		IsBeside: func(target wire.Location) bool { return c.isBeside(target, folder) },
	})
}

// isBeside reports whether a target is on the same disk as a folder of this computer. Like the checks of a transfer, it does not wait long.
func (c *realCore) isBeside(target wire.Location, folder string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), c.files.own.patience)
	defer cancel()
	p, err := c.files.Below(ctx, target, wire.Folder) // an encrypted folder can be on this disk too
	if err != nil || p.Parts != nil {
		return false
	}
	is := make(chan bool, 1) // the function can still be running when onDisk has returned
	_ = c.files.own.onDisk(ctx, p.Connection, []string{p.Path}, func(_ context.Context, _ *places, names []string) error {
		is <- rcl.OnOneDisk(names[0], folder)
		return nil
	})
	select {
	case yes := <-is:
		return yes
	default:
		return false
	}
}

// handed are the drops for the API.
type handed struct {
	*drops.Service
	core *realCore
}

// Drops returns the drops for the API.
func (c *realCore) Drops() api.Drops { return handed{c.drops, c} }

// Create implements api.Drops. It refuses what the transfer would be refused for at the end, when all the files are here.
func (h handed) Create(ctx context.Context, n wire.NewDrop) (wire.Drop, error) {
	if err := checkFolder("target", n.Target.Path); err != nil {
		return wire.Drop{}, err
	}
	if isInTrash(n.Target.Path) {
		return wire.Drop{}, wire.Errorf(wire.CodeBadRequest, "%q is in a trash; choose another folder", n.Target.Path).WithField("target")
	}
	h.core.using.RLock()
	defer h.core.using.RUnlock()
	if err := h.core.mayCreate(ctx, &wire.NewTransfer{Target: &n.Target, TargetHas: n.TargetHas, OnConflict: n.OnConflict}); err != nil {
		return wire.Drop{}, err
	}
	// The files wait as they are. That is asked only here: what waits there already is deleted all the same once it has arrived.
	err := h.core.files.past("", h.core.onThisComputer(h.Folder), wire.Folder)
	if e, ok := errors.AsType[*wire.Error](err); ok && e.Code == wire.CodeBadRequest {
		return wire.Drop{}, wire.Errorf(wire.CodeCannotWrite, "filebridge would keep the files in %s until they are copied, but that is in the encrypted folder “%s”, and there everybody could read them. Copy the files from a pane, or remove that connection and encrypt another folder.", h.Folder, h.core.files.Label(e.Details.Connection))
	} else if err != nil {
		return wire.Drop{}, err
	}
	return h.Service.Create(n)
}
